//go:build !lite && !liteweb

package editor

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"streambridge/internal/assets"
	"streambridge/internal/config"
)

const (
	bundleV2Format        = "streambridge-solution-v2"
	bundleV2Limit         = 69 << 20
	bundleV2MediaLimit    = 64 << 20
	bundleV2FileLimit     = 32 << 20
	bundleV2MediaCount    = 16
	bundleV2ManifestLimit = 16 << 10
	bundleV2Config        = "gateway.template.yaml"
	bundleV2Workflows     = "workflows.yaml"
	bundleV2ManifestName  = "manifest.json"
	bundleV2MediaPrefix   = "assets/"
)

var (
	errBundleV2Archive      = errors.New("方案包清单、文件结构或 SHA-256 校验不符")
	errBundleV2Dependencies = errors.New("模板引用了无效、重名或过多的素材")
	errBundleV2Workflow     = errors.New("方案包工作流格式无效或含无法移植的内容")
	errBundleV2Secret       = errors.New("方案包包含凭据、签名地址或物理云台配置")
)

type bundleV2Entry struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type bundleV2Manifest struct {
	Format  string          `json:"format"`
	Schema  int             `json:"schema"`
	Entries []bundleV2Entry `json:"entries"`
}

type solutionBundleV2 struct {
	Config       config.Config
	ConfigYAML   []byte
	Workflows    []workflowGraphDefinition
	Media        []assets.PortableMedia
	Dependencies []string
}

func bundleV2EntryLimit(name string) (int64, bool) {
	switch name {
	case bundleV2Config:
		return maxConfigTemplateBytes, true
	case bundleV2Workflows:
		return workflowSetYAMLLimit, true
	}
	filename, ok := strings.CutPrefix(name, bundleV2MediaPrefix)
	if !ok {
		return 0, false
	}
	limit, err := assets.PortableMediaName(filename)
	return min(limit, bundleV2FileLimit), err == nil
}

func readBundleV2(reader io.ReaderAt, size int64) (solutionBundleV2, error) {
	var bundle solutionBundleV2
	if size < 22 || size > bundleV2Limit || !boundedBundleV2Directory(reader, size) {
		return bundle, errBundleV2Archive
	}
	archive, err := zip.NewReader(reader, size)
	if err != nil || len(archive.File) < 3 || len(archive.File) > bundleV2MediaCount+3 {
		return bundle, errBundleV2Archive
	}
	files := make(map[string]*zip.File, len(archive.File))
	folded := make(map[string]bool, len(archive.File))
	for _, file := range archive.File {
		name := file.Name
		limit, ok := bundleV2EntryLimit(name)
		if name == bundleV2ManifestName {
			limit, ok = bundleV2ManifestLimit, true
		}
		key := strings.ToLower(name)
		if !ok || folded[key] || !file.Mode().IsRegular() || file.Flags&1 != 0 || file.UncompressedSize64 == 0 || file.UncompressedSize64 > uint64(limit) {
			return bundle, errBundleV2Archive
		}
		folded[key] = true
		files[name] = file
	}
	manifestBody, err := readBundleV2Entry(files[bundleV2ManifestName], bundleV2ManifestLimit)
	if err != nil {
		return bundle, errBundleV2Archive
	}
	var manifest bundleV2Manifest
	decoder := json.NewDecoder(bytes.NewReader(manifestBody))
	decoder.DisallowUnknownFields()
	if !uniqueWorkflowFields(manifestBody, map[string]bool{"format": true, "schema": true, "entries": true}) ||
		decoder.Decode(&manifest) != nil || decoder.Decode(new(any)) != io.EOF || manifest.Format != bundleV2Format || len(manifest.Entries) != len(files)-1 {
		return bundle, errBundleV2Archive
	}
	delete(files, bundleV2ManifestName)
	var configYAML, workflowYAML []byte
	var mediaTotal int64
	for _, item := range manifest.Entries {
		file := files[item.Name]
		if file == nil || item.Size != int64(file.UncompressedSize64) {
			return bundle, errBundleV2Archive
		}
		delete(files, item.Name)
		var hash [sha256.Size]byte
		if n, err := hex.Decode(hash[:], []byte(item.SHA256)); err != nil || n != len(hash) || len(item.SHA256) != hex.EncodedLen(len(hash)) {
			return bundle, errBundleV2Archive
		}
		switch item.Name {
		case bundleV2Config, bundleV2Workflows:
			data, err := readBundleV2Entry(file, item.Size)
			if err != nil || sha256.Sum256(data) != hash {
				return bundle, errBundleV2Archive
			}
			if item.Name == bundleV2Config {
				configYAML = data
			} else {
				workflowYAML = data
			}
		default:
			mediaTotal += item.Size
			if mediaTotal > bundleV2MediaLimit {
				return bundle, errBundleV2Archive
			}
			bundle.Media = append(bundle.Media, assets.PortableMedia{
				Name: strings.TrimPrefix(item.Name, bundleV2MediaPrefix), Size: item.Size, Hash: hash, Open: file.Open,
			})
		}
	}
	if len(configYAML) == 0 || len(workflowYAML) == 0 {
		return bundle, errBundleV2Archive
	}
	if err := readBundleV2Configuration(&bundle, configYAML, workflowYAML, manifest.Schema); err != nil {
		return solutionBundleV2{}, err
	}
	return bundle, nil
}

// Check central-directory bounds before archive/zip allocates one header per
// record. v2 uses short, ordinary ZIP records, no disk splits or ZIP64.
func boundedBundleV2Directory(reader io.ReaderAt, size int64) bool {
	const endLength = 22
	tail := make([]byte, min(size, (1<<16)-1+endLength))
	if _, err := reader.ReadAt(tail, size-int64(len(tail))); err != nil {
		return false
	}
	endSig := []byte{0x50, 0x4b, 0x05, 0x06}
	endIndex := bytes.LastIndex(tail, endSig)
	if endIndex < 0 || len(tail)-endIndex < endLength {
		return false
	}
	end := tail[endIndex:]
	count := int(binary.LittleEndian.Uint16(end[10:12]))
	directorySize := int64(binary.LittleEndian.Uint32(end[12:16]))
	directoryOffset := int64(binary.LittleEndian.Uint32(end[16:20]))
	endOffset := size - int64(len(end))
	if binary.LittleEndian.Uint32(end[4:8]) != 0 || binary.LittleEndian.Uint16(end[8:10]) != uint16(count) ||
		count < 3 || count > bundleV2MediaCount+3 || directorySize < 46*int64(count) || directorySize > 16<<10 ||
		directoryOffset+directorySize != endOffset || int(binary.LittleEndian.Uint16(end[20:22])) != len(end)-endLength {
		return false
	}
	data := make([]byte, directorySize)
	if _, err := reader.ReadAt(data, directoryOffset); err != nil {
		return false
	}
	for range count {
		if len(data) < 46 || binary.LittleEndian.Uint32(data[:4]) != 0x02014b50 {
			return false
		}
		length := 46 + int(binary.LittleEndian.Uint16(data[28:30])) + int(binary.LittleEndian.Uint16(data[30:32])) + int(binary.LittleEndian.Uint16(data[32:34]))
		if length > len(data) {
			return false
		}
		data = data[length:]
	}
	return len(data) == 0
}

func readBundleV2Entry(file *zip.File, limit int64) ([]byte, error) {
	if file == nil {
		return nil, errBundleV2Archive
	}
	reader, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil || int64(len(data)) > limit || uint64(len(data)) != file.UncompressedSize64 {
		return nil, errBundleV2Archive
	}
	return data, nil
}

func readBundleV2Configuration(bundle *solutionBundleV2, configYAML, workflowYAML []byte, schema int) error {
	cfg, err := parseImportedTemplate(configYAML)
	if err != nil {
		return err
	}
	if cfg.SchemaVersion != schema {
		return errBundleV2Archive
	}
	for _, source := range cfg.Sources {
		if source.ONVIF != (config.ONVIFConfig{}) {
			return errBundleV2Secret
		}
	}
	// The deployment file belongs to the receiving host, even if a ZIP
	// produced elsewhere specifies a relative filename.
	cfg.WorkflowSetFile = ""
	cfg.WorkflowSet = nil
	cfg.VariablePersistence = nil
	configYAML, err = yaml.Marshal(cfg)
	if err != nil || len(configYAML) > maxConfigTemplateBytes || bundleHasEmbeddedSecret(configYAML) {
		return errBundleV2Secret
	}
	var workflow workflowYAMLSet
	if decodeWorkflowYAML(bytes.NewReader(workflowYAML), workflowSetYAMLLimit, &workflow) != nil || workflow.Schema != workflowSetSchema || workflow.Graphs == nil {
		return errBundleV2Workflow
	}
	for i := range workflow.Graphs {
		workflow.Graphs[i].Paused = true
	}
	if _, err := compileEditorGraphs(workflow.Graphs, cfg.VariableNamespaces...); err != nil || !portableWorkflowDefinitions(workflow.Graphs) {
		return errBundleV2Workflow
	}
	dependencies, err := bundleV2Dependencies(cfg, bundle.Media)
	if err != nil {
		return err
	}
	bundle.Config, bundle.ConfigYAML, bundle.Workflows, bundle.Dependencies = cfg, configYAML, workflow.Graphs, dependencies
	return nil
}

func bundleV2Dependencies(cfg config.Config, media []assets.PortableMedia) ([]string, error) {
	names := make(map[string]string)
	bundled := make(map[string]string, len(media))
	for _, item := range media {
		bundled[strings.ToLower(item.Name)] = item.Name
	}
	add := func(name string) bool {
		if name == "" {
			return true
		}
		key := strings.ToLower(name)
		if included := bundled[key]; included != "" {
			return name == included
		}
		if prior, ok := names[key]; ok {
			return prior == name
		}
		if _, err := assets.ImportLimit(name); err != nil || len(names)+len(media) >= assets.MaxEntries {
			return false
		}
		names[key] = name
		return true
	}
	if !add(cfg.Branding.LogoFile) || !add(cfg.Branding.LoginLogoFile) {
		return nil, errBundleV2Dependencies
	}
	for _, source := range cfg.Sources {
		if source.VirtualSource == nil {
			continue
		}
		for _, file := range source.VirtualSource.AssetFiles() {
			if !add(file) {
				return nil, errBundleV2Dependencies
			}
		}
	}
	for _, filter := range cfg.Filters {
		if filter.Enhancement != nil && !add(filter.Enhancement.ReferenceFile) {
			return nil, errBundleV2Dependencies
		}
		for _, layer := range filter.AllLayers() {
			generated := layer.Data != nil && layer.Data.Variable != ""
			if !add(layer.Font) || !generated && !add(layer.File) {
				return nil, errBundleV2Dependencies
			}
		}
	}
	dependencies := make([]string, 0, len(names))
	for _, name := range names {
		dependencies = append(dependencies, name)
	}
	slices.Sort(dependencies)
	return dependencies, nil
}

func writeBundleV2(ctx context.Context, output *os.File, schema int, cfg, workflows []byte, catalog *assets.Catalog, names []string) error {
	archive := zip.NewWriter(output)
	manifest := bundleV2Manifest{Format: bundleV2Format, Schema: schema, Entries: make([]bundleV2Entry, 0, len(names)+2)}
	write := func(name string, emit func(io.Writer) (int64, error)) error {
		file, err := archive.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			return err
		}
		hash := sha256.New()
		size, err := emit(io.MultiWriter(file, hash))
		if err != nil {
			return err
		}
		manifest.Entries = append(manifest.Entries, bundleV2Entry{Name: name, Size: size, SHA256: hex.EncodeToString(hash.Sum(nil))})
		return nil
	}
	for _, part := range []struct {
		name    string
		content []byte
	}{{bundleV2Config, cfg}, {bundleV2Workflows, workflows}} {
		if err := write(part.name, func(w io.Writer) (int64, error) {
			n, err := w.Write(part.content)
			return int64(n), err
		}); err != nil {
			return err
		}
	}
	remaining := int64(bundleV2MediaLimit)
	for _, name := range names {
		if err := write(bundleV2MediaPrefix+name, func(w io.Writer) (int64, error) {
			size, err := catalog.WritePortableMedia(ctx, name, w, min(remaining, bundleV2FileLimit))
			remaining -= size
			return size, err
		}); err != nil {
			return err
		}
	}
	body, err := json.Marshal(manifest)
	if err != nil || len(body) > bundleV2ManifestLimit {
		return errBundleV2Archive
	}
	file, err := archive.CreateHeader(&zip.FileHeader{Name: bundleV2ManifestName, Method: zip.Store})
	if err != nil {
		return err
	}
	if _, err := file.Write(body); err != nil {
		return err
	}
	return archive.Close()
}
