//go:build !lite && !liteweb

package editor

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/config"
)

const cleanupTokenAge = 2 * time.Minute
const cleanupReadBudget = 15 * time.Second

// The key is created on demand, and preview proofs are short-lived and
// stateless. Cleanup never creates a background worker or a media process.
var cleanupKey = sync.OnceValue(rand.Text)

type cleanupItem struct {
	File       string   `json:"file"`
	Bytes      int64    `json:"bytes"`
	Status     string   `json:"status"`
	Protection []string `json:"protection,omitempty"`
}

type cleanupTotals struct {
	Entries int   `json:"entries"`
	Bytes   int64 `json:"bytes"`
}

func (total *cleanupTotals) add(bytes int64) {
	total.Entries++
	total.Bytes += bytes
}

type cleanupBill struct {
	Usage      assets.Usage  `json:"usage"`
	Other      cleanupTotals `json:"other"`
	Candidates cleanupTotals `json:"candidates"`
	Protected  cleanupTotals `json:"protected"`
	Unverified cleanupTotals `json:"unverified"`
	Items      []cleanupItem `json:"items"`
}

type cleanupReferences struct {
	files      map[string]cleanupProtection
	incomplete bool
}

type cleanupProtection uint8

const (
	cleanupSaved cleanupProtection = 1 << iota
	cleanupRunning
	cleanupActive
	cleanupVersion
	cleanupHistory
)

func (r *cleanupReferences) mark(file string, protection cleanupProtection) {
	name := strings.ToLower(file)
	if found, ok := r.files[name]; ok {
		r.files[name] = found | protection
	}
}

func (r *cleanupReferences) collect(cfg *config.Config, stage, version cleanupProtection) {
	walkAssetReferences(cfg, func(file *string, _ assetReference, _ string) { r.mark(*file, stage) })
	for _, family := range cfg.AssetVersions {
		r.mark(family.Current.File, version)
		for _, entry := range family.Previous {
			r.mark(entry.File, version)
		}
	}
}

func (r cleanupReferences) reasons(file string) []string {
	var reasons []string
	if r.incomplete {
		reasons = append(reasons, "unknown")
	}
	protection := r.files[strings.ToLower(file)]
	for index, label := range []string{"saved", "running", "active", "version", "history"} {
		if protection&(1<<index) != 0 {
			reasons = append(reasons, label)
		}
	}
	return reasons
}

func (s *Server) collectCleanupHistory(refs *cleanupReferences) {
	s.historyMu.RLock()
	items := slices.Clone(s.history)
	s.historyMu.RUnlock()
	for _, item := range items {
		candidate, err := config.ParseTemplate(item.raw)
		if err != nil {
			refs.incomplete = true
			return
		}
		refs.collect(&candidate, cleanupHistory, cleanupHistory)
	}
}

func (s *Server) snapshotCleanupReferences(files map[string]cleanupProtection) (cleanupReferences, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, revision, err := s.read()
	running, _ := s.gateway.ConfigSnapshot()
	refs := cleanupReferences{files: files, incomplete: err != nil}
	refs.collect(&saved, cleanupSaved, cleanupVersion)
	refs.collect(&running, cleanupRunning, cleanupVersion)
	for _, file := range s.gateway.ActiveAssetFiles() {
		refs.mark(file, cleanupActive)
	}
	s.collectCleanupHistory(&refs)
	return refs, revision
}

func (s *Server) cleanupAssets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		fail(w, http.StatusMethodNotAllowed, "请使用 POST 检查或清理直播副本")
		return
	}
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if !sameOrigin(r) || err != nil || kind != "application/json" {
		fail(w, http.StatusForbidden, "仅允许同源 JSON 副本清理请求")
		return
	}
	var input struct {
		Action   string `json:"action"`
		File     string `json:"file"`
		Revision string `json:"revision"`
		Proof    string `json:"proof"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF ||
		input.Action == "inspect" && (input.File != "" || input.Revision != "" || input.Proof != "") ||
		input.Action != "inspect" && !assets.IsOptimizedCopyName(input.File) ||
		input.Action == "preview" && (input.Revision != "" || input.Proof != "") ||
		input.Action == "delete" && (input.Revision == "" || input.Proof == "") {
		fail(w, http.StatusBadRequest, "请检查清理操作、文件名、配置修订和预检凭据")
		return
	}
	if input.Action != "inspect" && input.Action != "preview" && input.Action != "delete" {
		fail(w, http.StatusBadRequest, "不支持该副本清理操作")
		return
	}
	if !optimizations.TryLock() {
		w.Header().Set("Retry-After", "2")
		fail(w, http.StatusTooManyRequests, "已有副本生成或清理请求，请稍后重试")
		return
	}
	defer optimizations.Unlock()
	catalog, err := assets.FromEnvironment()
	if err != nil {
		assetFailure(w, assets.Metadata{}, err)
		return
	}
	defer catalog.Close()
	index, err := catalog.OptimizationIndex()
	if err != nil {
		fail(w, http.StatusConflict, "副本登记索引不可读，请检查素材目录权限和索引完整性")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), cleanupReadBudget)
	defer cancel()
	if input.Action == "inspect" {
		s.inspectCleanup(ctx, w, catalog, index)
		return
	}
	entry, ok := index[input.File]
	if !ok {
		fail(w, http.StatusConflict, "此文件没有优化登记。可从原素材重新生成并校验后再登记。")
		return
	}
	refs, revision := s.snapshotCleanupReferences(map[string]cleanupProtection{input.File: 0})
	item := cleanupItem{File: input.File, Bytes: entry.Bytes, Protection: refs.reasons(input.File)}
	if input.Action == "preview" && len(item.Protection) != 0 {
		item.Status = "protected"
		respond(w, http.StatusOK, item)
		return
	}
	var expires string
	if input.Action == "delete" {
		if len(item.Protection) != 0 {
			assetFailure(w, assets.Metadata{File: input.File}, assets.ErrInUse)
			return
		}
		if expires, ok = cleanupExpiry(input.Proof); !ok || input.Revision != revision {
			fail(w, http.StatusConflict, "配置已变化或预检已过期，请重新检查该副本")
			return
		}
	}
	digest, fileRevision, err := catalog.OptimizedFingerprint(ctx, input.File)
	if err != nil {
		assetFailure(w, assets.Metadata{File: input.File}, err)
		return
	}
	if digest != entry.Digest {
		fail(w, http.StatusConflict, "副本内容与优化登记不一致，请保留该文件并检查来源")
		return
	}
	if input.Action == "preview" {
		item.Status = "verified"
		expires = strconv.FormatInt(time.Now().Add(cleanupTokenAge).Unix(), 10)
		proof := s.cleanupProof(expires, revision, entry, fileRevision)
		respond(w, http.StatusOK, struct {
			cleanupItem
			Revision string `json:"revision"`
			Proof    string `json:"proof"`
		}{item, revision, proof})
		return
	}
	if !hmac.Equal([]byte(input.Proof), []byte(s.cleanupProof(expires, revision, entry, fileRevision))) {
		fail(w, http.StatusConflict, "预检不匹配，请重新检查该副本")
		return
	}
	if !s.lockBundleV2(w) {
		return
	}
	defer s.configImportMu.Unlock()
	tx := s.beginAssetCommit(w)
	if tx == nil {
		return
	}
	defer tx.close()
	if err := s.removeVerifiedCopy(ctx, catalog, input.File, revision, fileRevision); err != nil {
		assetFailure(w, assets.Metadata{File: input.File}, err)
		return
	}
	respond(w, http.StatusOK, map[string]any{"deleted": true, "file": input.File, "bytes": entry.Bytes})
}

func (s *Server) inspectCleanup(ctx context.Context, w http.ResponseWriter, catalog *assets.Catalog, index map[string]assets.OptimizedCopy) {
	usage, copies := catalog.OptimizedUsage(ctx)
	if err := ctx.Err(); err != nil {
		assetFailure(w, assets.Metadata{}, err)
		return
	}
	bill := cleanupBill{Usage: usage, Other: cleanupTotals{usage.Entries, usage.Bytes}, Items: make([]cleanupItem, 0, len(copies))}
	if len(copies) == 0 {
		respond(w, http.StatusOK, bill)
		return
	}
	files := make(map[string]cleanupProtection, len(copies))
	for _, copy := range copies {
		files[copy.File] = 0
	}
	refs, _ := s.snapshotCleanupReferences(files)
	for _, copy := range copies {
		item := cleanupItem{File: copy.File, Bytes: copy.SizeBytes, Protection: refs.reasons(copy.File)}
		entry, registered := index[copy.File]
		switch {
		case !registered:
			item.Status = "unregistered"
			bill.Unverified.add(item.Bytes)
		case entry.Bytes != item.Bytes:
			item.Status = "changed"
			bill.Unverified.add(item.Bytes)
		case len(item.Protection) != 0:
			item.Status = "protected"
			bill.Protected.add(item.Bytes)
		default:
			item.Status = "candidate"
			bill.Candidates.add(item.Bytes)
		}
		bill.Other.Entries--
		bill.Other.Bytes -= item.Bytes
		bill.Items = append(bill.Items, item)
	}
	respond(w, http.StatusOK, bill)
}

func cleanupExpiry(proof string) (string, bool) {
	expires, mac, found := strings.Cut(proof, ".")
	if !found || len(mac) != 2*sha256.Size {
		return "", false
	}
	stamp, err := strconv.ParseInt(expires, 10, 64)
	now := time.Now()
	return expires, err == nil && stamp >= now.Unix() && stamp <= now.Add(cleanupTokenAge).Unix()
}

func (s *Server) cleanupProof(expires, revision string, entry assets.OptimizedCopy, file assets.FileRevision) string {
	hash := hmac.New(sha256.New, []byte(cleanupKey()))
	fmt.Fprintf(hash, "%q\n%q\n%s\n%s\n%s\n%s\n%s\n%s", s.path, s.code, expires, revision, entry.File, entry.SourceDigest, entry.Digest, file.OptimizedIdentity())
	return expires + "." + hex.EncodeToString(hash.Sum(nil))
}

func (s *Server) removeVerifiedCopy(ctx context.Context, catalog *assets.Catalog, file, revision string, fileRevision assets.FileRevision) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	saved, current, err := s.read()
	if err != nil || current != revision {
		return assets.ErrChanged
	}
	refs := cleanupReferences{files: map[string]cleanupProtection{file: 0}}
	if saved.ReferencesAsset(file) {
		return assets.ErrInUse
	}
	s.collectCleanupHistory(&refs)
	if len(refs.reasons(file)) != 0 {
		return assets.ErrInUse
	}
	remove := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return catalog.RemoveOptimizedCopy(fileRevision)
	}
	if s.gateway == nil {
		return remove()
	}
	unused, err := s.gateway.RemoveAssetIfUnused(file, remove)
	if !unused && err == nil {
		return assets.ErrInUse
	}
	return err
}
