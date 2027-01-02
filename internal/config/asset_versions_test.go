package config

import "testing"

func TestAssetVersionFamilyAndProtection(t *testing.T) {
	base := Config{}
	const oldName = "clip.mp4"
	const nextName = "clip-next.mp4"
	baseID := base.AssetVersionFamily(oldName)
	if baseID == "" || baseID != (Config{}).AssetVersionFamily(oldName) {
		t.Fatal("untracked path did not yield a stable family ID")
	}
	base.AssetVersions = []AssetFamily{{ID: baseID, Current: AssetVersion{File: oldName, SHA256: string(makeHex('a', 64))}, Previous: []AssetVersion{{File: "clip-older.mp4", SHA256: string(makeHex('b', 64))}}}}
	if base.AssetVersionFamily(oldName) != baseID || !base.AssetVersionPinned(oldName) || !base.AssetVersionPinned("clip-older.mp4") {
		t.Fatal("tracked family or version protection was lost")
	}
	if base.AssetVersionSuccessor(oldName, nextName) {
		t.Fatal("unregistered successor was accepted")
	}
	base.AssetVersions = append(base.AssetVersions, AssetFamily{ID: initialAssetFamilyID(nextName), Current: AssetVersion{File: nextName, SHA256: string(makeHex('c', 64))}, Previous: []AssetVersion{{File: oldName, SHA256: string(makeHex('a', 64))}}})
	if !base.AssetVersionSuccessor(oldName, nextName) {
		t.Fatal("selective successor was not recognized")
	}
}

func TestValidateAssetVersionsRejectsConflictingHistory(t *testing.T) {
	valid := AssetFamily{ID: initialAssetFamilyID("clip.mp4"), Current: AssetVersion{File: "clip.mp4", SHA256: string(makeHex('a', 64))}}
	if (Config{AssetVersions: []AssetFamily{valid}}).ValidateAssetVersions() != nil {
		t.Fatal("valid version family was rejected")
	}
	for _, families := range [][]AssetFamily{
		{valid, valid},
		{{ID: valid.ID, Current: valid.Current, Previous: []AssetVersion{{File: "clip-old.mp4", SHA256: "bad"}}}},
		{{ID: valid.ID, Current: valid.Current, Previous: []AssetVersion{{File: "clip.mp4", SHA256: valid.Current.SHA256}}}},
	} {
		if (Config{AssetVersions: families}).ValidateAssetVersions() == nil {
			t.Fatalf("invalid version family accepted: %#v", families)
		}
	}
}

func makeHex(ch byte, size int) []byte {
	result := make([]byte, size)
	for i := range result {
		result[i] = ch
	}
	return result
}
