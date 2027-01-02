//go:build lite || liteweb

package whipout

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"sync"

	"streambridge/internal/media"
)

type Output struct {
	once sync.Once
}

func Start(context.Context, *media.Fanout, string) (*Output, error) {
	return nil, errors.New("WHIP output requires the standard edition of StreamBridge")
}

func Prepare(context.Context, *media.Fanout, string, string) (func() *Output, error) {
	return nil, errors.New("WHIP output requires the standard edition of StreamBridge")
}

func (o *Output) Close() {
	if o != nil {
		o.once.Do(func() {})
	}
}

func (*Output) ReplaceInput(*media.Fanout)           {}
func (*Output) ReplaceBinding(*media.Fanout, string) {}

func ValidateURL(address string) error {
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return errors.New("invalid WHIP endpoint URL")
	}
	if u.Port() != "" {
		port, err := strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 {
			return errors.New("invalid WHIP endpoint URL")
		}
	}
	return nil
}
