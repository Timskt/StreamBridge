//go:build lite || liteweb

package srtout

import (
	"context"
	"errors"
	"net/url"
	"strconv"

	"streambridge/internal/media"
)

var errUnsupported = errors.New("SRT output requires the standard edition of StreamBridge")

type Output struct{}

func Start(context.Context, *media.Fanout, string) (*Output, error) {
	return nil, errUnsupported
}

func Prepare(context.Context, *media.Fanout, string, string) (func() *Output, error) {
	return nil, errUnsupported
}

func (*Output) Close() {}

func (*Output) ReplaceInput(*media.Fanout)           {}
func (*Output) ReplaceBinding(*media.Fanout, string) {}

func ValidateURL(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "srt" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errors.New("invalid SRT output URL")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return errors.New("invalid SRT output URL")
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return errors.New("invalid SRT output URL")
	}
	if passphrase := query.Get("passphrase"); passphrase != "" && (len(passphrase) < 10 || len(passphrase) > 79) {
		return errors.New("invalid SRT output URL")
	}
	return nil
}
