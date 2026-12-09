package storage

import "testing"

func TestParseUsage(t *testing.T) {
	// Header + root filesystem + a data disk + two pseudo filesystems.
	out := `Filesystem Mounted-on Type 1B-blocks Used Available
/dev/mapper/rl-root / xfs 85899345920 18253611008 67645734912
/dev/vdb /srv/nfs/media xfs 107374182400 32212254720 75161927680
159.195.137.119:/srv/nfs/umkim-thin /var/lib/kubelet/pods/abc/volumes/nfs xfs 107374182400 32212254720 75161927680
/dev /run tmpfs 1073741824 4096 1073737728
/dev/shm /dev/shm tmpfs 4294967296 0 4294967296
`
	us := ParseUsage(out)
	if len(us) != 2 {
		t.Fatalf("got %d usages, want 2: %+v", len(us), us)
	}
	if us[0].Mountpoint != "/" || us[0].FSType != "xfs" {
		t.Errorf("root row = %+v", us[0])
	}
	if us[0].Size != 85899345920 || us[0].Used != 18253611008 || us[0].Avail != 67645734912 {
		t.Errorf("root sizes = %+v", us[0])
	}
	if us[1].Mountpoint != "/srv/nfs/media" || us[1].Source != "/dev/vdb" {
		t.Errorf("data row = %+v", us[1])
	}
}

func TestParseUsageSkipsHeaderAndGarbage(t *testing.T) {
	if got := ParseUsage("not a table\n\n"); len(got) != 0 {
		t.Fatalf("got %+v, want none", got)
	}
}
