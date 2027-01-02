package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const watchFormat = "streambridge/evidence-1"

type watchEntry struct {
	Format      string         `json:"format"`
	Type        string         `json:"type"`
	At          time.Time      `json:"observed_at"`
	ElapsedMS   int64          `json:"elapsed_ms"`
	HTTPMS      *int64         `json:"http_ms,omitempty"`
	Issue       string         `json:"issue,omitempty"`
	Sample      *watchSnapshot `json:"sample,omitempty"`
	Diagnostics *watchIncident `json:"diagnostics,omitempty"`
}

type watchReport struct {
	Samples, Gaps    int
	IncidentFailures int
	Issue            string
}

func runWatch(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("fleet watch", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("config", "", "配置单个在线节点的 YAML 清单")
	output := flags.String("output", "", "新建脱敏 NDJSON 证据文件")
	interval := flags.Duration("interval", 10*time.Second, "状态采样间隔，2 秒至 1 分钟")
	duration := flags.Duration("duration", 30*time.Minute, "采样时长，2 秒至 2 小时")
	timeout := flags.Duration("timeout", 3*time.Second, "单次请求超时，最长 10 秒")
	err := flags.Parse(args)
	if err != nil || flags.NArg() != 0 || *path == "" || *output == "" || *interval < 2*time.Second || *interval > time.Minute || *duration < *interval || *duration > 2*time.Hour || *timeout <= 0 || *timeout > 10*time.Second {
		fmt.Fprintln(stderr, "用法 fleet watch -config nodes.local.yaml -output incident.ndjson [选项]")
		flags.SetOutput(stderr)
		flags.PrintDefaults()
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	nodes, err := inventory(*path)
	if err != nil || len(nodes) != 1 || nodes[0].Diagnostics != "" || nodes[0].Role == "observer" {
		fmt.Fprintln(stderr, "连续采样需要一个 editor 或 read_only 在线节点")
		return 2
	}
	file, err := os.OpenFile(*output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Fprintln(stderr, "无法新建证据文件，请检查路径或指定未使用的文件名")
		return 2
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	result, err := watchNode(ctx, nodes[0], fleetClient(*timeout), file, *interval, *duration)
	if errors.Join(err, file.Close()) != nil {
		fmt.Fprintln(stderr, "无法保存证据文件，已写入的完整行可能仍可读取")
		return 2
	}
	fmt.Fprintf(stdout, "有效采样 %d，缺口 %d\n", result.Samples, result.Gaps)
	if result.Issue != "" {
		fmt.Fprintln(stdout, "末次诊断", result.Issue)
	}
	if result.IncidentFailures > 0 {
		fmt.Fprintln(stdout, "异常窗口读取失败", result.IncidentFailures)
	}
	if result.Gaps > 0 || result.IncidentFailures > 0 || result.Issue != "" || ctx.Err() != nil {
		return 1
	}
	return 0
}

// One caller writes one synced line per observation. Per-request limits and
// absolute window bounds apply even when every request fails.
func watchNode(ctx context.Context, n node, client *http.Client, file *os.File, interval, duration time.Duration) (watchReport, error) {
	var result watchReport
	encoder := json.NewEncoder(file)
	start := time.Now()
	entry := func(kind string) watchEntry {
		at := time.Now()
		return watchEntry{Format: watchFormat, Type: kind, At: at.UTC(), ElapsedMS: at.Sub(start).Milliseconds()}
	}
	write := func(row watchEntry) error {
		if err := encoder.Encode(row); err != nil {
			return err
		}
		return file.Sync()
	}
	diagnosticDelay := max(time.Minute, 4*interval)
	nextIncident := diagnosticDelay
	for scheduled := time.Duration(0); scheduled <= duration && ctx.Err() == nil; {
		row := entry("sample")
		requestStart := time.Now()
		data, role, issue := n.readRuntime(ctx, client, "/api/status", 4<<20)
		row.HTTPMS = new(time.Since(requestStart).Milliseconds())
		if issue == "" {
			if role != "" && role != "editor" && role != "read_only" {
				issue = "role_mismatch"
			} else {
				row.Sample, issue = decodeWatchSnapshot(data)
			}
		}
		if issue == "" {
			result.Samples++
		} else {
			row.Type, row.Issue = "gap", issue
			if ctx.Err() != nil {
				row.Issue = "interrupted"
			}
			result.Gaps++
		}
		if err := write(row); err != nil {
			return result, err
		}
		if row.Sample != nil && row.Sample.Gateway.Alerts > 0 && time.Since(start) >= nextIncident && scheduled != duration && time.Since(start) < duration {
			evidence := watchEvidence(ctx, n, client, entry("incident"))
			if evidence.Issue != "" {
				result.IncidentFailures++
			}
			if err := write(evidence); err != nil {
				return result, err
			}
			nextIncident = time.Since(start) + diagnosticDelay
		}
		if scheduled == duration || time.Since(start) >= duration {
			break
		}
		// If a request outlasts one or more intervals, skip those slots.
		// Sampling wall time and elapsed time make that gap visible.
		next := max(scheduled+interval, (time.Since(start)/interval+1)*interval)
		scheduled = min(next, duration)
		timer := time.NewTimer(time.Until(start.Add(scheduled)))
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	row := watchEvidence(ctx, n, client, entry("diagnostics"))
	result.Issue = row.Issue
	return result, write(row)
}

func watchEvidence(ctx context.Context, n node, client *http.Client, row watchEntry) watchEntry {
	if ctx.Err() != nil {
		row.Issue = "interrupted"
		return row
	}
	requestStart := time.Now()
	data, role, issue := n.readRuntime(ctx, client, "/api/diagnostics", 32<<20)
	row.HTTPMS = new(time.Since(requestStart).Milliseconds())
	row.Issue = issue
	if issue != "" {
		return row
	}
	if role != "" && role != "editor" && role != "read_only" {
		row.Issue = "role_mismatch"
		return row
	}
	row.Diagnostics, row.Issue = decodeWatchIncident(data)
	return row
}
