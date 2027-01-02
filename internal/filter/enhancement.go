//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/enhance"
)

const sampleLabel = "enhancement_sample"
const controlExpression = "mod(round(t*10000000),1000)"
const colorExpression = "(mod(floor(round(t*10000000)/1000)+4,10)-4)"

// Static adjustments change the filter topology. Gamma and contrast remain
// on the per-frame path when the topology stays the same.
func staticStrength(e *config.Enhancement) int {
	if e.Mode == "analyze" || e.Saturation == 0 && e.Warmth == 0 && e.Denoise == 0 && e.Dehaze == 0 && e.Detail == 0 && !e.Deblock && !e.Stabilize && e.Model == "" && len(e.Zones) == 0 {
		return 0
	}
	return e.StrengthPercent()
}

func enhancementGraph(e *config.Enhancement, width, height int, selection string) (string, error) {
	if e == nil {
		return "[0:v]setpts=PTS-STARTPTS" + selection, nil
	}
	var graph strings.Builder
	// Reading a strictly private sub-ms field avoids extra input pipes, new
	// network listeners, dynamic filter reinitialization and encode restarts.
	format := "gray"
	if e.AutoColor {
		format = "rgb24"
	}
	fmt.Fprintf(&graph, "[0:v]settb=1/10000000,split=2[adjust][measure];[measure]setpts='floor(PTS/10000)*10000',select='isnan(prev_selected_t)+gte(t-prev_selected_t+0.0005,%d)',scale=%d:%d:flags=area,format=%s[%s];[adjust]", e.Interval(), config.MeterWidth, config.MeterHeight, format, sampleLabel)
	strength := float64(staticStrength(e)) / 100
	selectAfterEffects := strength > 0 && e.Stabilize
	if strength > 0 {
		for i, zone := range e.Zones {
			if zone.Action == "original" {
				selectAfterEffects = true
				fmt.Fprintf(&graph, "split[adj%d][orig%d];[adj%d]", i, i, i)
			}
		}
	}
	warmth := float64(e.Warmth) * 0.0015 * strength
	saturation := 1 + float64(e.Saturation)/100*strength
	gammaWeight := 1 - float64(e.Highlights)*0.007
	// FFmpeg's eq applies the luma curve and chroma changes before the masks.
	red, blue := fmt.Sprintf("%.4f", 1+warmth), fmt.Sprintf("%.4f", 1-warmth)
	if e.AutoColor {
		red += "+0.02*" + colorExpression
		blue += "-0.02*" + colorExpression
	}
	fmt.Fprintf(&graph, "eq=gamma='0.72+0.04*floor(%s/25)':contrast='1+0.02*(mod(%s,25)-12)':gamma_weight=%.4f:gamma_r='%s':gamma_b='%s':saturation=%.4f:eval=frame,", controlExpression, controlExpression, gammaWeight, red, blue, saturation)
	graph.WriteString(normalizeEnhancementTime)
	// Original-region blends align both inputs at the decoded cadence.
	// Stabilization also needs adjacent decoded frames to track motion.
	if !selectAfterEffects {
		graph.WriteString(selection)
	}
	if strength == 0 {
		return graph.String(), nil
	}
	if e.Model != "" {
		if width*height > 1280*720 || width > 1280 || height > 1280 {
			return "", errors.New("enhancement model input exceeds the 720p budget")
		}
		graph.WriteByte(',')
		graph.WriteString(modelGraph(e.Model, width, height))
	}
	if e.Deblock {
		graph.WriteString(",deblock=filter=weak")
	}
	if e.Denoise > 0 {
		level := float64(e.Denoise) * strength / 100
		fmt.Fprintf(&graph, ",hqdn3d=%.3f:%.3f:%.3f:%.3f", 6*level, 4*level, 8*level, 6*level)
	}
	if e.Dehaze > 0 {
		level := float64(e.Dehaze) * strength / 100
		fmt.Fprintf(&graph, ",unsharp=11:11:%.4f:5:5:0,eq=contrast=%.4f:saturation=%.4f", .8*level, 1+.18*level, 1+.06*level)
	}
	if e.Detail > 0 {
		fmt.Fprintf(&graph, ",unsharp=5:5:%.4f:5:5:0", float64(e.Detail)*strength*.014)
	}
	for i, z := range e.Zones {
		if err := enhancementZone(&graph, i, z, width, height, strength); err != nil {
			return "", err
		}
	}
	if e.Stabilize {
		if width < 128 || height < 128 {
			return "", errors.New("stabilization requires at least 128 pixels on each axis")
		}
		graph.WriteString(",deshake=rx=16:ry=16:edge=clamp:search=less")
	}
	if selectAfterEffects {
		graph.WriteString(selection)
	}
	return graph.String(), nil
}

const normalizeEnhancementTime = "setpts='floor(PTS/10000)*10000',settb=1/1000,setpts=PTS-STARTPTS"

// Crop only the requested region. Even coordinates make chroma offsets
// deterministic. No branch can bypass layers, including later privacy masks.
func enhancementZone(graph *strings.Builder, i int, z config.EnhancementZone, width, height int, strength float64) error {
	x, y := int(z.X*float64(width)/100)&^1, int(z.Y*float64(height)/100)&^1
	w, h := int(z.Width*float64(width)/100)&^1, int(z.Height*float64(height)/100)&^1
	if min(w, h) < 8 {
		return fmt.Errorf("enhancement zone %d requires at least 8 pixels on each axis", i+1)
	}
	crop := fmt.Sprintf("crop=%d:%d:%d:%d", w, h, x, y)
	fmt.Fprintf(graph, ",split[basezone%d][local%d];[local%d]%s", i, i, i, crop)
	if z.Action == "original" {
		fmt.Fprintf(graph, "[oldzone%d];[orig%d]%s,%s", i, i, normalizeEnhancementTime, crop)
	} else {
		fmt.Fprintf(graph, ",split[oldzone%d][newzone%d];[newzone%d]", i, i, i)
		switch z.Action {
		case "shadows":
			graph.WriteString("eq=gamma=1.85:gamma_weight=0.8")
		case "highlights":
			graph.WriteString("eq=gamma=0.74:contrast=0.94")
		case "detail":
			graph.WriteString("unsharp=5:5:1.4:5:5:0")
		}
	}
	fmt.Fprintf(graph, "[adjusted%d];[adjusted%d][oldzone%d]blend=", i, i, i)
	alpha := float64(z.Strength) * strength / 100
	if z.Feather == 0 {
		fmt.Fprintf(graph, "all_opacity=%.5f", alpha)
	} else {
		fmt.Fprintf(graph, "all_expr='B+(A-B)*%.5f*min(1,min(min(X,W-1-X),min(Y,H-1-Y))*100/(min(W,H)*%d))'", alpha, z.Feather)
	}
	fmt.Fprintf(graph, "[patch%d];[basezone%d][patch%d]overlay=x=%d:y=%d:shortest=1", i, i, i, x, y)
	return nil
}

func enhancementOutput(args []string, e *config.Enhancement) []string {
	if e == nil {
		return args
	}
	codec := "pgm"
	if e.AutoColor {
		codec = "ppm"
	}
	return append(args, "-map", "["+sampleLabel+"]", "-an", "-c:v", codec, "-threads", "1", "-flush_packets", "1", "-f", "image2pipe", "pipe:2")
}

// FFmpeg emits a fixed-length PGM or PPM over the stderr pipe. A framing reader
// handles arbitrary partial writes and preserves sanitized diagnostic hints.
// No sample pixels are written to disk or included in a status response.
type enhancementProbe struct {
	meter            *enhance.Controller
	log              *errorLog
	marker, sample   []byte
	position, header int
}

func newEnhancementProbe(meter *enhance.Controller, log *errorLog, rgb bool) *enhancementProbe {
	magic, size := "P5", enhance.Pixels
	if rgb {
		magic, size = "P6", enhance.Pixels*3
	}
	marker := fmt.Sprintf("%s\n%d %d\n255\n", magic, config.MeterWidth, config.MeterHeight)
	return &enhancementProbe{meter: meter, log: log, marker: []byte(marker), sample: make([]byte, size)}
}

func (w *enhancementProbe) Write(input []byte) (int, error) {
	size := len(input)
	for len(input) > 0 {
		if w.header == len(w.marker) {
			taken := copy(w.sample[w.position:], input)
			w.position += taken
			input = input[taken:]
			if w.position == len(w.sample) {
				if len(w.sample) == enhance.Pixels {
					w.meter.Sample((*[enhance.Pixels]byte)(w.sample), time.Now())
				} else {
					w.meter.SampleRGB((*[enhance.Pixels * 3]byte)(w.sample), time.Now())
				}
				w.position, w.header = 0, 0
				clear(w.sample[:])
			}
			continue
		}
		if w.header == 0 {
			pos := bytes.IndexByte(input, w.marker[0])
			if pos < 0 {
				w.log.Write(input)
				break
			}
			if pos > 0 {
				w.log.Write(input[:pos])
				input = input[pos:]
			}
		}
		if input[0] == w.marker[w.header] {
			w.header++
			input = input[1:]
		} else {
			w.log.Write(w.marker[:w.header])
			w.header = 0
		}
	}
	return size, nil
}

// EnhancementInPlace separates meter/strategy settings from the few graph
// topology parameters. Disabled and enabled graphs cross a worker boundary.
func EnhancementInPlace(a, b *config.Enhancement) bool {
	if a == nil || b == nil {
		return a == b
	}
	// Brightness, contrast, source masks, external hints, lock, references
	// and temporary overrides are consumed by the existing worker.
	if a.Interval() != b.Interval() || a.Highlights != b.Highlights || a.Saturation != b.Saturation || a.Warmth != b.Warmth || a.AutoColor != b.AutoColor {
		return false
	}
	return staticStrength(a) == staticStrength(b) && a.Denoise == b.Denoise && a.Detail == b.Detail && a.Dehaze == b.Dehaze &&
		a.Deblock == b.Deblock && a.Stabilize == b.Stabilize && a.Model == b.Model && slices.Equal(a.Zones, b.Zones) &&
		a.ReferenceFile == b.ReferenceFile && (a.ReferenceFile == "" || slices.Equal(a.Regions, b.Regions))
}

func (p *Processing) QualityAlert(now time.Time) enhance.QualityAlert {
	if !p.mu.TryLock() {
		return enhance.QualityAlert{}
	}
	defer p.mu.Unlock()
	if p.state != "encoding" || p.firstAt.IsZero() {
		return enhance.QualityAlert{}
	}
	return p.meter.QualityAlert(now)
}

func (p *Processing) SetEnhancement(spec *config.Enhancement) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.enhancementSpec = spec
	if p.meter != nil && spec != nil {
		p.meter.Configure(spec, time.Now())
	}
}

func (p *Processing) SetEnhancementEnvironment(snapshot *enhance.Environment) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.enhancementEnvironment = snapshot
	if p.meter != nil {
		p.meter.SetEnvironment(snapshot)
	}
}

func (p *Processing) SetEnhancementStorage(storage enhance.Storage, sourceID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.enhancementStorage, p.enhancementIdentity = storage, sourceID
}

func (p *Processing) openEnhancement(spec *config.Enhancement, filterID string) *enhance.Controller {
	if spec == nil {
		return nil
	}
	if p == nil {
		return enhance.New(spec)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.enhancementSpec != nil {
		spec = p.enhancementSpec
	}
	p.meter = enhance.NewWithStorage(spec, p.enhancementStorage, p.enhancementIdentity+"\x00"+filterID)
	p.meter.SetEnvironment(p.enhancementEnvironment)
	return p.meter
}
