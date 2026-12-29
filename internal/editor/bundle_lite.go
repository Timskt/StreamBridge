//go:build lite || liteweb

package editor

import "net/http"

func (*Server) exportBundleV2(w http.ResponseWriter, _ *http.Request) {
	fail(w, http.StatusNotImplemented, "方案包 v2 需要 Standard 版")
}

func (*Server) importBundleV2(w http.ResponseWriter, _ *http.Request) {
	fail(w, http.StatusNotImplemented, "方案包 v2 需要 Standard 版")
}
