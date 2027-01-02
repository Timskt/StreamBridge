package editor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/virtualsource"
)

func checkVirtualCrops(ctx context.Context, sources []config.Source) error {
	var catalog *assets.Catalog
	var checked map[string]assets.Metadata
	for _, source := range sources {
		if source.VirtualSource == nil {
			continue
		}
		for i, item := range source.VirtualSource.Playlist {
			if item.Crop == nil {
				continue
			}
			if catalog == nil {
				var err error
				catalog, err = assets.FromEnvironment()
				if err != nil {
					return errors.New("画面裁剪需要可访问的受控素材目录")
				}
				defer catalog.Close()
				bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				ctx = bounded
				checked = make(map[string]assets.Metadata)
			}
			metadata, ok := checked[item.File]
			if !ok {
				var err error
				metadata, err = catalog.Probe(ctx, item.File)
				if err != nil {
					return fmt.Errorf("节目 %d 的裁剪素材无法读取，请检查素材或稍后重试", i+1)
				}
				checked[item.File] = metadata
			}
			if err := virtualsource.ValidateClipLength(item, metadata, source.VirtualSource.FPS); errors.Is(err, virtualsource.ErrClipCrop) {
				return fmt.Errorf("节目 %d 的裁剪区域超出素材画面", i+1)
			} else if err != nil {
				return fmt.Errorf("节目 %d 的入点或时长超出素材范围", i+1)
			}
		}
	}
	return nil
}
