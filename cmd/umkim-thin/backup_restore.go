package main

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/rborso/umkim-thin/internal/app"
	"github.com/rborso/umkim-thin/internal/backup"
	"github.com/rborso/umkim-thin/internal/catalog"
)

// reinstallAppsFromArchive brings back the catalog releases recorded in a
// backup that are missing from the cluster. It uses the archived per-app Helm
// values (state/apps/<name>-values.yaml, restored before this runs), not the
// catalog defaults: the credentials, storage classes and app settings in the
// archive have to match the volume data that is restored next.
//
// The caller must restore the archive's state first, then call this, then
// restore the volumes. A fresh install creates the PVCs that a snapshot restore
// replaces and a file-copy restore extracts into.
func reinstallAppsFromArchive(
	in *app.Installer,
	entries []catalog.Entry,
	mf backup.Manifest,
	stateDir string,
	logf func(string, ...any),
) ([]string, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	installed, err := in.List()
	if err != nil {
		return nil, fmt.Errorf("list installed apps: %w", err)
	}
	have := make(map[string]bool, len(installed))
	for _, a := range installed {
		have[a.Name] = true
	}
	byName := make(map[string]catalog.Entry, len(entries))
	for _, e := range entries {
		byName[e.Name] = e
	}

	var out []string
	for _, rec := range mf.Apps {
		if have[rec.Name] {
			continue
		}
		e, ok := byName[rec.Name]
		if !ok {
			return out, fmt.Errorf("backup names app %s, but the catalog has no such entry", rec.Name)
		}
		path := filepath.Join(stateDir, "apps", rec.Name+"-values.yaml")
		raw, err := os.ReadFile(path)
		if err != nil {
			return out, fmt.Errorf("reading archived values for %s: %w", rec.Name, err)
		}
		var values map[string]any
		if err := yaml.Unmarshal(raw, &values); err != nil {
			return out, fmt.Errorf("parsing archived values for %s: %w", rec.Name, err)
		}
		if len(values) == 0 {
			return out, fmt.Errorf("archived values for %s are empty", rec.Name)
		}
		logf("reinstalling %s (chart %s) from archived values", rec.Name, rec.ChartVersion)
		res, err := in.Install(e, app.Options{
			ChartVersion:  rec.ChartVersion,
			ConfirmBackup: true,
			RestoreValues: values,
		})
		if err != nil {
			return out, fmt.Errorf("reinstalling %s: %w", rec.Name, err)
		}
		logf("  %s is back at chart %s", res.Name, res.Chart)
		out = append(out, rec.Name)
	}
	return out, nil
}

// archiveApps returns the app names a restore should consider. The manifest is
// the source of truth; an archive written before the app inventory existed has
// none.
func archiveApps(mf backup.Manifest) []string {
	names := make([]string, 0, len(mf.Apps))
	for _, a := range mf.Apps {
		names = append(names, a.Name)
	}
	return names
}
