// Command fleet checks StreamBridge instances through existing loopback
// forwards or local diagnostic snapshots. It never starts a listener.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/status"
)

type node struct {
	Name        string `yaml:"name"`
	Port        uint16 `yaml:"port"`
	WebPort     uint16 `yaml:"web_port"`
	CodeEnv     string `yaml:"code_env"`
	CodeFile    string `yaml:"code_file"`
	Role        string `yaml:"role"`
	Diagnostics string `yaml:"diagnostics_file"`
}

const roleHeader = "X-StreamBridge-Role"

func supportedRole(role string) bool {
	return role == "editor" || role == "read_only" || role == "observer"
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("读取失败或超出大小限制")
	}
	return data, nil
}

func readFile(path string, limit int64, private bool) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit ||
		private && runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("文件、大小或权限无效")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("读取时文件已被替换")
	}
	if opened.Size() > limit || private && runtime.GOOS != "windows" && opened.Mode().Perm()&0077 != 0 {
		return nil, errors.New("文件大小或权限无效")
	}
	data := make([]byte, opened.Size())
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, err
	}
	var extra [1]byte
	if n, err := f.Read(extra[:]); n != 0 || err != io.EOF {
		return nil, errors.New("文件在读取时发生变化")
	}
	return data, nil
}

func inventory(path string) ([]node, error) {
	data, err := readFile(path, 1<<20, false)
	if err != nil {
		return nil, errors.New("无法读取节点清单，请检查 -config 路径和文件大小")
	}
	var input struct {
		Nodes []node `yaml:"nodes"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || len(input.Nodes) == 0 {
		return nil, errors.New("清单无效，请检查 YAML 字段、端口和 nodes 列表")
	}
	name := regexp.MustCompile(`^[\p{L}\p{N}_-]{1,64}$`)
	env := regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]*$`)
	seen := make(map[string]bool)
	resolve := func(file string) string {
		if file == "" || filepath.IsAbs(file) {
			return file
		}
		return filepath.Join(filepath.Dir(path), file)
	}
	for i := range input.Nodes {
		n := &input.Nodes[i]
		if !name.MatchString(n.Name) || seen[n.Name] {
			return nil, fmt.Errorf("第 %d 个节点的别名无效或重复", i+1)
		}
		seen[n.Name] = true
		if n.Diagnostics != "" {
			if n.Port != 0 || n.WebPort != 0 || n.CodeFile != "" || n.CodeEnv != "" || n.Role != "" {
				return nil, fmt.Errorf("第 %d 个节点同时指定了文件和在线参数", i+1)
			}
			n.Diagnostics = resolve(n.Diagnostics)
			continue
		}
		if n.Port == 0 || (n.CodeFile == "") == (n.CodeEnv == "") || n.CodeEnv != "" && !env.MatchString(n.CodeEnv) {
			return nil, fmt.Errorf("第 %d 个节点需要有效 port 和唯一的 code_file 或 code_env", i+1)
		}
		if n.Role != "" && !supportedRole(n.Role) {
			return nil, fmt.Errorf("第 %d 个节点的 role 必须为 observer、read_only 或 editor", i+1)
		}
		n.CodeFile = resolve(n.CodeFile)
		if n.WebPort == 0 {
			n.WebPort = n.Port
		}
	}
	return input.Nodes, nil
}

func (n node) live(client *http.Client, r *result) string {
	data, role, issue := n.readRuntime(context.Background(), client, "/api/status", 4<<20)
	if issue != "" {
		return issue
	}
	if role == "observer" {
		var current observerSnapshot
		if json.Unmarshal(data, &current) != nil || current.Running == nil || current.Streams == nil || len(current.Streams) > 128 {
			return "invalid_status"
		}
		r.Role = role
		r.measureObserver(current)
		return ""
	}
	var current struct {
		snapshot
		Running *bool `json:"running"`
	}
	if json.Unmarshal(data, &current) != nil || current.Running == nil || *current.Running && len(current.Sources) == 0 {
		return "invalid_status"
	}
	current.snapshot.Running = *current.Running
	r.Role = role
	r.measure(&current.snapshot)
	return ""
}

func (n node) readRuntime(ctx context.Context, client *http.Client, endpoint string, limit int64) (data []byte, role, issue string) {
	var code string
	if n.CodeFile != "" {
		data, err := readFile(n.CodeFile, 160, true)
		if err != nil {
			return nil, "", "code_file"
		}
		var newline bool
		code, newline = strings.CutSuffix(string(data), "\n")
		if newline {
			code = strings.TrimSuffix(code, "\r")
		}
	} else {
		code = os.Getenv(n.CodeEnv)
	}
	// Match the gateway's printable ASCII format for random and fixed codes.
	if len(code) < 8 || len(code) > 128 || strings.IndexFunc(code, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return nil, "", "invalid_code"
	}
	url := fmt.Sprintf("http://127.0.0.1:%d%s", n.Port, endpoint)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", "invalid_request"
	}
	// A local forward may use a different port than the Web listener. The
	// gateway checks the listener's exact Host and Origin even on GET.
	req.Host = fmt.Sprintf("127.0.0.1:%d", n.WebPort)
	req.Header.Set("Origin", "http://"+req.Host)
	req.Header.Set("Authorization", "Bearer "+code)
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", "unreachable"
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, "", "unauthorized"
	case http.StatusForbidden:
		if supportedRole(resp.Header.Get(roleHeader)) || resp.Header.Get(roleHeader) == "integration" || resp.Header.Get(roleHeader) == "viewer" {
			return nil, "", "forbidden"
		}
		return nil, "", "wrong_origin"
	default:
		return nil, "", "http_status"
	}
	roles := resp.Header.Values(roleHeader)
	role = resp.Header.Get(roleHeader)
	if len(roles) > 1 || role != "" && !supportedRole(role) || n.Role != "" && role != n.Role {
		return nil, "", "role_mismatch"
	}
	data, err = readLimited(resp.Body, limit)
	if err != nil {
		return nil, "", "invalid_status"
	}
	return data, role, ""
}

// Only the final sample is needed. Reuse one raw buffer instead of building
// up to 120 full source/target trees or decoding the incident history.
type latestSample struct{ status.Sample }

func (s *latestSample) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return errors.New("诊断文件缺少采样列表")
	}
	var last json.RawMessage
	for dec.More() {
		if err := dec.Decode(&last); err != nil {
			return err
		}
	}
	return json.Unmarshal(last, &s.Sample)
}

func (n node) inspect(client *http.Client, maxAge time.Duration) result {
	r := result{Name: n.Name, Mode: "web"}
	if n.Diagnostics == "" {
		if issue := n.live(client, &r); issue != "" {
			r.add(issue)
		}
		return r
	}
	r.Mode = "file"
	data, err := readFile(n.Diagnostics, 32<<20, false)
	var d struct {
		Format    string            `json:"format"`
		Samples   latestSample      `json:"samples"`
		Playbacks []status.Playback `json:"playbacks"`
	}
	if err != nil || json.Unmarshal(data, &d) != nil || d.Format != "streambridge/diagnostics-1" {
		r.add("invalid_diagnostics")
		return r
	}
	last := d.Samples.Sample
	if last.Time.IsZero() || last.Running && len(last.Sources) == 0 {
		r.add("invalid_diagnostics")
		return r
	}
	age := time.Since(last.Time)
	r.AgeSeconds = new(int64(age / time.Second))
	if age > maxAge || age < -maxAge {
		r.add("stale")
	}
	if d.Playbacks != nil {
		last.Playbacks = d.Playbacks
	}
	r.measure(&snapshot{Snapshot: last.Snapshot})
	return r
}

func fleetClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 32 << 10},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       timeout,
	}
}

func collect(nodes []node, parallel int, timeout, maxAge time.Duration) report {
	client := fleetClient(timeout)
	report := report{ObservedAt: time.Now().UTC(), Nodes: make([]result, len(nodes)), Total: len(nodes)}
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(len(nodes), parallel) {
		wg.Go(func() {
			for i := range jobs {
				report.Nodes[i] = nodes[i].inspect(client, maxAge)
			}
		})
	}
	for i := range nodes {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	for _, node := range report.Nodes {
		if node.Healthy {
			report.Healthy++
		}
	}
	return report
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 && args[0] == "watch" {
		return runWatch(args[1:], stdout, stderr)
	}
	flags := flag.NewFlagSet("fleet", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("config", "", "节点清单的 YAML 文件路径")
	parallel := flags.Int("parallel", 4, "并发节点数，1 至 32")
	timeout := flags.Duration("timeout", 3*time.Second, "单节点 HTTP 超时")
	maxAge := flags.Duration("max-age", 30*time.Second, "诊断文件最近一次采样的最大时差")
	asJSON := flags.Bool("json", false, "输出 JSON")
	err := flags.Parse(args)
	if err != nil || flags.NArg() != 0 || *path == "" || *parallel < 1 || *parallel > 32 || *timeout <= 0 || *maxAge <= 0 {
		fmt.Fprintln(stderr, "用法 fleet -config nodes.local.yaml [选项]")
		flags.SetOutput(stderr)
		flags.PrintDefaults()
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	nodes, err := inventory(*path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	report := collect(nodes, *parallel, *timeout, *maxAge)
	if *asJSON {
		err = json.NewEncoder(stdout).Encode(report)
	} else {
		_, err = io.WriteString(stdout, report.String())
	}
	if err != nil {
		fmt.Fprintln(stderr, "输出巡检结果失败")
		return 2
	}
	if report.Healthy != report.Total {
		return 1
	}
	return 0
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
