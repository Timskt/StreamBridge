package config

import "os"

const VariableSnapshotSuffix = ".streambridge-variables.json"

// PersistVariables gives an explicit YAML setting precedence over the legacy
// startup environment variable. A missing setting with no override is off.
func (c Config) PersistVariables() bool {
	if c.VariablePersistence != nil {
		return *c.VariablePersistence
	}
	return os.Getenv("STREAMBRIDGE_PERSIST_VARIABLES") == "1"
}

// VariableSnapshotPaths are reserved even before the first variable is set.
func VariableSnapshotPaths(configPath string) [3]string {
	path := configPath + VariableSnapshotSuffix
	return [3]string{path, path + ".lock", path + ".pending"}
}
