//go:build lite || liteweb

package editor

import (
	"net/http"

	"streambridge/internal/assets"
)

func (s *Server) replaceAsset(w http.ResponseWriter, _ *http.Request) {
	assetFailure(w, assets.Metadata{}, assets.ErrDisabled)
}

func (s *Server) optimizeAsset(w http.ResponseWriter, _ *http.Request) {
	assetFailure(w, assets.Metadata{}, assets.ErrDisabled)
}

func (s *Server) cleanupAssets(w http.ResponseWriter, _ *http.Request) {
	assetFailure(w, assets.Metadata{}, assets.ErrDisabled)
}

type assetStoryboardCache struct{}

func (*assetStoryboardCache) clear(bool) {}

func (s *Server) assetStoryboard(w http.ResponseWriter, _ *http.Request) {
	assetFailure(w, assets.Metadata{}, assets.ErrDisabled)
}

func assetOptimizationPlan(assets.Metadata) any { return nil }
