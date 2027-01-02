//go:build !lite && !liteweb

package assets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"io"
)

// MediaVersionDigest fingerprints an already inspected local dependency.
// Reopen through the same root and verify both endpoints of the read. A
// replacement image must decode through its final row, beyond DecodeConfig.
func (c *Catalog) MediaVersionDigest(ctx context.Context, plan PortableMediaPlan, decodeImage bool) (string, error) {
	if plan.Status != "local" || plan.info == nil || (plan.Metadata.Kind != "image" && plan.Metadata.Kind != "video") {
		return "", ErrInvalid
	}
	item, file, before, err := c.open(plan.Name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if !sameRevision(plan.info, before) {
		return "", ErrChanged
	}
	hash := sha256.New()
	if decodeImage && item.Kind == "image" {
		// Bound the read even if an external writer grows the file in place.
		data := io.TeeReader(io.LimitReader(file, plan.Size), hash)
		if _, _, err := image.Decode(data); err != nil {
			return "", ErrInvalid
		}
		if _, err := io.Copy(io.Discard, data); err != nil {
			return "", ErrChanged
		}
	} else if n, err := copyPortable(ctx, hash, file, plan.Size); err != nil || n != plan.Size {
		return "", ErrChanged
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if after, err := file.Stat(); err != nil || !sameRevision(before, after) {
		return "", ErrChanged
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
