//go:build !lite && !liteweb

package filter

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"streambridge/internal/config"
)

const motionCommandFile = "output-motion.cmd"

func (a *assets) stageMotion(track *config.MotionTrack, width, height int) (string, error) {
	if a.dir == "" {
		var err error
		a.dir, err = os.MkdirTemp("", "streambridge-filter-")
		if err != nil {
			return "", errors.New("unable to create temporary filter directory")
		}
	}
	var commands strings.Builder
	var initial motionCrop
	for index, frame := range track.Frames {
		next := frame
		if index+1 < len(track.Frames) {
			next = track.Frames[index+1]
			if int64(next.AtMS)*90 <= a.motionPhase {
				continue
			}
		}
		// Initialize crop and scale with the dimensions of the first frame.
		// FFmpeg 4.4 can use a stale scaling context when the first command
		// changes the geometry before the first frame reaches scale.
		start := float64(int64(frame.AtMS)*90-a.motionPhase) / 90000
		duration := float64(next.AtMS-frame.AtMS) / 1000
		if commands.Len() == 0 {
			initial = newMotionCrop(frame, next, motionFraction("0", start, duration), width, height)
		}
		writeMotionSegment(&commands, start, duration, newMotionCrop(frame, next, motionFraction("T", start, duration), width, height))
	}
	if os.WriteFile(filepath.Join(a.dir, motionCommandFile), []byte(commands.String()), 0600) != nil {
		return "", errors.New("unable to stage output motion")
	}
	return "sendcmd=f=" + motionCommandFile + "," + initial.filter(), nil
}

func motionFraction(clock string, start, duration float64) string {
	if duration == 0 {
		return ""
	}
	return fmt.Sprintf("clip((%s-(%.9f))/%.3f,0,1)", clock, start, duration)
}

type motionCrop struct{ width, height, x, y string }

func (c motionCrop) filter() string {
	return fmt.Sprintf("crop@motion=w='%s':h='%s':x='%s':y='%s'", c.width, c.height, c.x, c.y)
}

func newMotionCrop(from, to config.MotionFrame, phase string, width, height int) motionCrop {
	x, y := fmt.Sprintf("%.9f", from.X), fmt.Sprintf("%.9f", from.Y)
	zoom := fmt.Sprintf("%.9f", from.Zoom)
	if phase != "" {
		// Interpolate center linearly and zoom geometrically, as in local replay.
		x = fmt.Sprintf("(%.9f%+.9f*%s)", from.X, to.X-from.X, phase)
		y = fmt.Sprintf("(%.9f%+.9f*%s)", from.Y, to.Y-from.Y, phase)
		zoom = fmt.Sprintf("(%.9f*exp(%.9f*%s))", from.Zoom, math.Log(to.Zoom/from.Zoom), phase)
	}
	zoom = "clip(" + zoom + ",1,8)"
	return motionCrop{
		width:  fmt.Sprintf("max(2,2*floor(%d/(2*%s)))", width, zoom),
		height: fmt.Sprintf("max(2,2*floor(%d/(2*%s)))", height, zoom),
		x:      fmt.Sprintf("2*floor(%d*clip(%s-0.5/%s,0,1-1/%s)/2)", width, x, zoom, zoom),
		y:      fmt.Sprintf("2*floor(%d*clip(%s-0.5/%s,0,1-1/%s)/2)", height, y, zoom, zoom),
	}
}

func writeMotionSegment(command *strings.Builder, start, duration float64, crop motionCrop) {
	fmt.Fprintf(command, "%.9f", max(0, start))
	if duration > 0 {
		fmt.Fprintf(command, "-%.9f", start+duration)
	}
	fmt.Fprintf(command, " [enter+expr] crop@motion w '%s', [enter+expr] crop@motion h '%s', ", crop.width, crop.height)
	fmt.Fprintf(command, "[enter+expr] crop@motion x '%s', [enter+expr] crop@motion y '%s';\n", crop.x, crop.y)
}
