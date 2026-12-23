package app

import (
	"context"
	"log/slog"
	"regexp"
)

// The default logger also receives free-form output from protocol libraries.
// Persist only known application events, without raw errors, payloads, URLs,
// request identifiers or inherited third-party attributes.
type eventHandler struct{ slog.Handler }

func (h eventHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h eventHandler) WithGroup(string) slog.Handler      { return h }

var logID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,96}$`)

func (h eventHandler) Handle(ctx context.Context, r slog.Record) error {
	switch r.Message {
	case "starting gateway", "gateway alert", "gateway alert cleared", "write diagnostics",
		"cannot read watched configuration", "configuration reload rejected", "GB28181 routes reloaded",
		"RTSP source exited", "RTSP source stopped; retrying", "RTSP transport switched",
		"RTSP video discontinuity, waiting for a keyframe", "RTSP video decode failed, waiting for a keyframe",
		"RTSP packet decode warning", "RTCP keyframe request failed", "RTSP decoder reset failed",
		"MPEG-PS video mux failed", "MPEG-PS audio mux failed", "G711 decode failed",
		"GB28181 target registered", "GB28181 registration failed", "GB28181 keepalive failed",
		"GB28181 unregister failed", "GB28181 target unregistered", "GB target schedule is invalid",
		"GB target schedule evaluation failed", "GB28181 INVITE accepted", "SIP INVITE ACK matched",
		"INVITE ACK timeout, released media session", "ignored ACK outside active dialog",
		"INVITE target mismatch", "rejected INVITE with invalid SDP", "rejected INVITE outside media_ips",
		"discarded malformed SIP CANCEL", "send CANCEL response failed", "send INVITE response failed",
		"send Catalog response failed", "SIP response failed", "open RTP session failed", "RTP send failed",
		"TCP media connected", "TCP media connection failed", "TCP media receiver closed connection", "TCP media read failed",
		"ONVIF PTZ command failed", "send DeviceControl response failed", "close retired camera controller",
		"ONVIF watchdog Stop failed, retrying", "Webhook alert delivery failed", "MQTT disconnected",
		"MQTT command queue full", "MQTT subscription timed out", "MQTT subscription failed", "MQTT scene trigger rejected",
		"MQTT subscription rejected by broker", "MQTT overlay update rejected", "MQTT recording trigger rejected",
		"CPU sampling unavailable, using worker count alone", "CPU sampling resumed", "Invalid filter",
		"Invalid overlay JSON, hiding data until the next valid update", "Invalid composite",
		"Composite stopped, retrying", "Filter stopped, retrying", "Filter placeholder failed":
	default:
		return nil
	}
	out := slog.NewRecord(r.Time, r.Level, r.Message, 0)
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "source", "target", "filter", "encoder", "version":
			if a.Value.Kind() == slog.KindString && logID.MatchString(a.Value.String()) {
				out.AddAttrs(a)
			}
		case "reason":
			if a.Value.Kind() == slog.KindString {
				switch a.Value.String() {
				case "packet_loss", "queue_overflow", "input_retry", "input_stalled", "keyframe_wait", "registration_retry", "output_stalled", "first_frame_wait",
					"tcp_dial", "tcp_dial_bind", "tcp_dial_route", "tcp_dial_timeout", "tcp_dial_refused":
					out.AddAttrs(a)
				}
			}
		case "expires", "attempt", "status", "retained", "retired", "started", "tcp", "delay":
			switch a.Value.Kind() {
			case slog.KindInt64, slog.KindUint64, slog.KindDuration, slog.KindBool:
				out.AddAttrs(a)
			}
		}
		return out.NumAttrs() < 8
	})
	return h.Handler.Handle(ctx, out)
}
