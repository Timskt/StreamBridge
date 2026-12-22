package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"gopkg.in/yaml.v3"

	"streambridge/internal/config"
)

// Legacy, unversioned documents use the v1 fields. Retain comments, omitted
// defaults and environment references, including the scalar types of GB IDs.
func migrateConfig(args []string) error {
	flags := flag.NewFlagSet("migrate", flag.ContinueOnError)
	source := flags.String("config", "configs/gateway.yaml", "existing YAML configuration")
	output := flags.String("out", "", "new private YAML file to create")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *output == "" {
		return errors.New("migrate requires --out <new configuration>")
	}
	raw, err := os.ReadFile(*source)
	if err != nil {
		return err
	}
	cfg, err := config.ParseTemplate(raw)
	if err != nil {
		return err
	}
	if cfg.ValidateTemplate() != nil {
		return errors.New("invalid configuration template, check the source file before migration")
	}
	if cfg.SchemaVersion == 0 {
		var doc yaml.Node
		if yaml.Unmarshal(raw, &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
			return errors.New("configuration must be a YAML mapping")
		}
		root := doc.Content[0]
		version := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(config.CurrentSchemaVersion)}
		found := false
		for i := 0; i < len(root.Content); i += 2 {
			if root.Content[i].Value == "schema_version" {
				root.Content[i+1] = version
				found = true
				break
			}
		}
		if !found {
			root.Content = append([]*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: "schema_version"}, version}, root.Content...)
		}
		raw, err = yaml.Marshal(&doc)
		if err != nil {
			return errors.New("could not encode configuration")
		}
		migrated, err := config.ParseTemplate(raw)
		if err != nil || migrated.SchemaVersion != config.CurrentSchemaVersion || migrated.ValidateTemplate() != nil {
			return errors.New("migrated template did not pass validation")
		}
	}
	// Publish a fully written file, failing atomically if the requested name
	// already exists. Never overwrite a live configuration or a backup.
	tmp, err := os.CreateTemp(filepath.Dir(*output), ".streambridge-migrate-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(raw)
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), *output); err != nil {
		return fmt.Errorf("create new configuration on a hard-link capable filesystem: %w", err)
	}
	fmt.Printf("created schema v%d configuration, verify it with validate before activation\n", config.CurrentSchemaVersion)
	return nil
}
