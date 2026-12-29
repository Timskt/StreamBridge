//go:build lite || liteweb

package assets

import (
	"context"
	"io"
	"os"
)

const Enabled = false

type Catalog struct{}

func FromEnvironment() (*Catalog, error)     { return nil, ErrDisabled }
func Open(string) (*Catalog, error)          { return nil, ErrDisabled }
func (*Catalog) Close() error                { return nil }
func (*Catalog) Remove(string) error         { return ErrDisabled }
func (*Catalog) Usage(context.Context) Usage { return Usage{} }
func (*Catalog) List(context.Context) (Inventory, error) {
	return Inventory{}, ErrDisabled
}
func (*Catalog) Probe(context.Context, string) (Metadata, error) {
	return Metadata{}, ErrDisabled
}
func (*Catalog) ReadImage(context.Context, string) ([]byte, Metadata, error) {
	return nil, Metadata{}, ErrDisabled
}
func ImportLimit(string) (int64, error) { return 0, ErrDisabled }
func (*Catalog) Import(context.Context, string, io.Reader) (Metadata, error) {
	return Metadata{}, ErrDisabled
}

type VideoHandle struct {
	File     *os.File
	Metadata Metadata
}

func (*VideoHandle) Close() error { return nil }
func (*Catalog) OpenVideo(context.Context, string) (*VideoHandle, error) {
	return nil, ErrDisabled
}
func ProbeAvailable() bool { return false }
