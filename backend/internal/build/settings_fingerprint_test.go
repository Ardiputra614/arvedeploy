package build

import (
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

func TestSettingsFingerprint(t *testing.T) {
	p := &models.Project{Preset: models.PresetGoBinary, BuildTarget: "./cmd/pos", OutputDir: "web/dist"}
	same := &models.Project{Preset: models.PresetGoBinary, BuildTarget: "cmd/pos", OutputDir: "web/dist/"}
	if SettingsFingerprint(p) != SettingsFingerprint(same) {
		t.Fatal("equivalent settings must give the same fingerprint")
	}
	for _, other := range []*models.Project{
		{Preset: models.PresetGoBinary, BuildTarget: "./cmd/cetak-windows", OutputDir: "web/dist"},
		{Preset: models.PresetGoBinary, BuildTarget: "./cmd/pos"},
		{Preset: models.PresetReactStatic, OutputDir: "web/dist"},
	} {
		if SettingsFingerprint(p) == SettingsFingerprint(other) {
			t.Fatalf("changed settings %+v must change the fingerprint", other)
		}
	}
}
