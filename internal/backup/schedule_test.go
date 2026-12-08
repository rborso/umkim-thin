package backup

import (
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScheduleValidate(t *testing.T) {
	good := Schedule{Enabled: true, Interval: "24h", Keep: 7, Snapshots: true, Compression: CompressionFastest}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid schedule rejected: %v", err)
	}
	off := Schedule{Enabled: false, Interval: "", Keep: 0}
	if err := off.Validate(); err != nil {
		t.Fatalf("a disabled schedule may keep an empty interval: %v", err)
	}
	for _, s := range []Schedule{
		{Enabled: true, Interval: "24h", Keep: -1},
		{Enabled: true, Interval: ""},
		{Enabled: true, Interval: "half a day"},
		{Enabled: true, Interval: "30m"},
		{Enabled: true, Interval: "800h"},
		{Enabled: true, Interval: "24h", Compression: "turbo"},
	} {
		if err := s.Validate(); err == nil {
			t.Fatalf("schedule %+v was accepted", s)
		}
	}
}

func TestCompressionPresets(t *testing.T) {
	cases := map[string]string{
		"":        CompressionDefault,
		"unknown": CompressionDefault,
		"none":    CompressionNone,
		"fastest": CompressionFastest,
		"BEST":    CompressionBest,
	}
	for in, want := range cases {
		if got := NormalizeCompression(in); got != want {
			t.Errorf("NormalizeCompression(%q) = %q, want %q", in, got, want)
		}
	}
	if got := CompressionLevel(CompressionFastest); got != 1 {
		t.Errorf("fastest level = %d, want 1", got)
	}
	if got := CompressionLevel(CompressionDefault); got != gzip.DefaultCompression {
		t.Errorf("default level = %d, want gzip default", got)
	}
	if got := CompressionLevel(CompressionBest); got != 9 {
		t.Errorf("best level = %d, want 9", got)
	}
	if got := CompressionLevel(CompressionNone); got != 0 {
		t.Errorf("none level = %d, want 0", got)
	}
}

func TestAddTargetCreatesAndWriteChecks(t *testing.T) {
	m, _, _ := newTestManager(t)
	root := t.TempDir()
	m.cfg.TargetRoot = root
	got, err := m.AddTarget("usb")
	if err != nil {
		t.Fatalf("AddTarget: %v", err)
	}
	if got.Name != "usb" || got.Path != filepath.Join(root, "usb") || !got.Writable {
		t.Fatalf("target = %+v", got)
	}
	entries, err := os.ReadDir(got.Path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("the write probe was left behind: %v", entries)
	}
	if _, err := m.AddTarget("bad/name"); err == nil {
		t.Fatal("a path-like target name was accepted")
	}
	if _, err := m.AddTarget("console"); err == nil {
		t.Fatal("the console target name was accepted")
	}
}

func TestAddTargetRequiresMountedRoot(t *testing.T) {
	m, _, _ := newTestManager(t)
	m.cfg.TargetRoot = filepath.Join(t.TempDir(), "missing")
	if _, err := m.AddTarget("usb"); err == nil || !strings.Contains(err.Error(), "not mounted") {
		t.Fatalf("AddTarget = %v, want a missing-root error", err)
	}
}

func TestFormatInterval(t *testing.T) {
	cases := map[time.Duration]string{
		0:                "",
		24 * time.Hour:   "24h",
		90 * time.Minute: "90m",
		36 * time.Hour:   "36h",
		90 * time.Second: "1m30s",
	}
	for in, want := range cases {
		if got := FormatInterval(in); got != want {
			t.Errorf("FormatInterval(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestNextRun(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	s := Schedule{Enabled: true, Interval: "24h"}
	if got := NextRun(Schedule{Enabled: false, Interval: "24h"}, now, now); !got.IsZero() {
		t.Fatalf("a disabled schedule has no next run, got %v", got)
	}
	if got := NextRun(s, time.Time{}, now); !got.Equal(now) {
		t.Fatalf("no archive should be due now, got %v", got)
	}
	if got, want := NextRun(s, now.Add(-time.Hour), now), now.Add(23*time.Hour); !got.Equal(want) {
		t.Fatalf("next = %v, want %v", got, want)
	}
	if got, want := NextRun(s, now.Add(-48*time.Hour), now), now.Add(-24*time.Hour); !got.Equal(want) {
		t.Fatalf("an overdue schedule = %v, want %v", got, want)
	}
}

func TestScheduleStorePersistsAndSignals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backup-schedule.json")
	def := Schedule{Enabled: true, Interval: "24h", Keep: 7, Snapshots: true, DataMode: DataSnapshot, Compression: CompressionDefault}
	st := NewScheduleStore(path, def)
	if got := st.Get(); got != def {
		t.Fatalf("default = %+v, want %+v", got, def)
	}
	changed := st.Changed()
	want := Schedule{Enabled: false, Interval: "12h", Keep: 3, Snapshots: false, DataMode: DataOff, Compression: CompressionDefault}
	if err := st.Set(want); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	case <-time.After(time.Second):
		t.Fatal("Set did not signal the running loop")
	}
	if got := st.Get(); got != want {
		t.Fatalf("Get = %+v, want %+v", got, want)
	}
	// A new store (a console restart) reads the saved value, not the default.
	if got := NewScheduleStore(path, def).Get(); got != want {
		t.Fatalf("reloaded = %+v, want %+v", got, want)
	}
	// An invalid schedule is refused and leaves the saved one alone.
	if err := st.Set(Schedule{Enabled: true, Interval: "nope"}); err == nil {
		t.Fatal("an invalid interval was accepted")
	}
	if got := st.Get(); got != want {
		t.Fatalf("a rejected Set changed the schedule: %+v", got)
	}
}

func TestScheduleStoreReloadsExternalEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backup-schedule.json")
	st := NewScheduleStore(path, Schedule{Enabled: false, Interval: "24h", Keep: 7, Snapshots: true})
	// Simulate the CLI writing the file from another process.
	other := NewScheduleStore(path, Schedule{})
	if err := other.Set(Schedule{Enabled: true, Interval: "6h", Keep: 2, Snapshots: false}); err != nil {
		t.Fatal(err)
	}
	if !st.Reload() {
		t.Fatal("Reload did not notice the external edit")
	}
	if got := st.Get(); got.Interval != "6h" || !got.Enabled || got.Keep != 2 {
		t.Fatalf("after reload = %+v", got)
	}
	if st.Reload() {
		t.Fatal("Reload reported a change twice")
	}
}

func TestScheduleStoreMissingOrCorruptFileUsesDefault(t *testing.T) {
	def := Schedule{Enabled: true, Interval: "24h", Keep: 7, Snapshots: true, DataMode: DataSnapshot, Compression: CompressionDefault}
	dir := t.TempDir()
	if got := NewScheduleStore(filepath.Join(dir, "missing.json"), def).Get(); got != def {
		t.Fatalf("missing file = %+v, want the default", got)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := NewScheduleStore(bad, def).Get(); got != def {
		t.Fatalf("corrupt file = %+v, want the default", got)
	}
}

// The console's schedule owns retention and the snapshot switch, so a change
// applies to the next backup without a restart.
func TestCreateUsesTheSchedulePolicy(t *testing.T) {
	m, _, _ := newTestManager(t)
	f := &fakeCluster{
		class: "longhorn-snapshot",
		pvcs:  []string{"gitea/gitea-data"},
	}
	m.cfg.Run = f.run
	m.cfg.Schedule = NewScheduleStore("", Schedule{Enabled: true, Interval: "24h", Keep: 1, Snapshots: false})
	ctx := context.Background()
	if _, err := m.Create(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(ctx, "two"); err != nil {
		t.Fatal(err)
	}
	list, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("kept %d archives, want the schedule's keep=1", len(list))
	}
	if len(f.applied) != 0 {
		t.Fatalf("snapshots were taken although the schedule disabled them: %v", f.applied)
	}
}

func TestCreateUsesTheScheduleCompression(t *testing.T) {
	m, _, _ := newTestManager(t)
	m.cfg.Schedule = NewScheduleStore("", Schedule{
		Enabled: false, Interval: "24h", Keep: 7, DataMode: DataOff,
		Compression: CompressionNone,
	})
	a, err := m.Create(context.Background(), "compressed")
	if err != nil {
		t.Fatal(err)
	}
	if a.Compression != CompressionNone {
		t.Fatalf("archive compression = %q, want none", a.Compression)
	}
	if a.TotalBytes < a.Size || a.TotalBytes == 0 {
		t.Fatalf("total size = %d, archive = %d", a.TotalBytes, a.Size)
	}
}

func TestTargetsListsMountedDirectories(t *testing.T) {
	m, _, _ := newTestManager(t)
	root := t.TempDir()
	for _, name := range []string{"nfs", "usb"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m.cfg.TargetRoot = root
	targets := m.Targets()
	if len(targets) != 3 {
		t.Fatalf("targets = %+v, want console + two mounts", targets)
	}
	if targets[0].Name != "console" || !targets[0].Default || !targets[0].Writable {
		t.Fatalf("first target = %+v", targets[0])
	}
	if targets[1].Name != "nfs" || targets[2].Name != "usb" {
		t.Fatalf("mounts are not sorted: %+v", targets[1:])
	}
	if !targets[1].Writable || targets[1].FreeBytes == 0 {
		t.Fatalf("mounted target = %+v", targets[1])
	}
}

func TestCreateUsesTheSelectedTarget(t *testing.T) {
	m, _, _ := newTestManager(t)
	root := t.TempDir()
	target := filepath.Join(root, "nfs")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	m.cfg.TargetRoot = root
	m.cfg.Schedule = NewScheduleStore("", Schedule{
		Enabled: true, Interval: "24h", Keep: 7, DataMode: DataOff, Target: target,
	})
	a, err := m.Create(context.Background(), "on-nfs")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, a.Name)); err != nil {
		t.Fatalf("the archive is not on the target: %v", err)
	}
	entries, err := os.ReadDir(m.cfg.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("the console directory is not empty: %v", entries)
	}
	list, err := m.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v, %v; want the target's archive", list, err)
	}
	if got, want := m.Dir(), target; got != want {
		t.Fatalf("Dir = %q, want the target %q", got, want)
	}
}

func TestTargetOutsideTheMountRootIsRejected(t *testing.T) {
	m, _, _ := newTestManager(t)
	root := t.TempDir()
	m.cfg.TargetRoot = root
	m.cfg.Schedule = NewScheduleStore("", Schedule{
		Enabled: true, Interval: "24h", DataMode: DataOff, Target: "/etc",
	})
	if _, err := m.Create(context.Background(), "escape"); err == nil ||
		!strings.Contains(err.Error(), "not mounted under") {
		t.Fatalf("Create = %v, want a target rejection", err)
	}
	if _, err := m.List(); err == nil {
		t.Fatal("List accepted a target outside the mount root")
	}
}

func TestScheduleTargetValidation(t *testing.T) {
	if err := (Schedule{Enabled: true, Interval: "24h", Target: "relative"}).Validate(); err == nil {
		t.Fatal("a relative target was accepted")
	}
	if err := (Schedule{Enabled: true, Interval: "24h", Target: "/backups/nfs"}).Validate(); err != nil {
		t.Fatalf("an absolute target was rejected: %v", err)
	}
}

func TestRemoveTargetSafety(t *testing.T) {
	m, _, _ := newTestManager(t)
	root := t.TempDir()
	m.cfg.TargetRoot = root

	// Empty added target removes.
	if _, err := m.AddTarget("usb"); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveTarget("usb"); err != nil {
		t.Fatalf("RemoveTarget(empty): %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "usb")); !os.IsNotExist(err) {
		t.Fatalf("target still exists: %v", err)
	}

	// A non-empty target is refused and left untouched.
	if _, err := m.AddTarget("full"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "full", "archive"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveTarget("full"); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("RemoveTarget(non-empty) = %v", err)
	}
	if err := os.Remove(filepath.Join(root, "full", "archive")); err != nil {
		t.Fatal(err)
	}

	// The selected schedule target is refused.
	if _, err := m.AddTarget("selected"); err != nil {
		t.Fatal(err)
	}
	sched := NewScheduleStore(filepath.Join(t.TempDir(), "schedule.json"), Schedule{})
	m.cfg.Schedule = sched
	if err := sched.Set(Schedule{Target: filepath.Join(root, "selected")}); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveTarget("selected"); err == nil || !strings.Contains(err.Error(), "selected") {
		t.Fatalf("RemoveTarget(selected) = %v", err)
	}
	if err := sched.Set(Schedule{}); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveTarget("selected"); err != nil {
		t.Fatalf("RemoveTarget after switch: %v", err)
	}

	// The console target and invalid names are refused.
	if err := m.RemoveTarget("console"); err == nil {
		t.Fatal("the console target was removed")
	}
	if err := m.RemoveTarget("bad/name"); err == nil {
		t.Fatal("a path-like name was accepted")
	}
	if err := m.RemoveTarget("missing"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("RemoveTarget(missing) = %v", err)
	}
	if err := m.RemoveTarget("full"); err != nil {
		t.Fatalf("RemoveTarget(emptied): %v", err)
	}
}
