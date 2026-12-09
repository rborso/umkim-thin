package main

import "testing"

func TestParseCPUMillis(t *testing.T) {
	cases := map[string]int64{
		"4":          4000,
		"250m":       250,
		"1500u":      2,
		"123456789n": 123,
		"":           0,
	}
	for in, want := range cases {
		if got := parseCPUMillis(in); got != want {
			t.Errorf("parseCPUMillis(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestParseBytes(t *testing.T) {
	cases := map[string]uint64{
		"1234Mi":  1234 << 20,
		"2Gi":     2 << 30,
		"512Ki":   512 << 10,
		"100M":    100 * 1e6,
		"1048576": 1048576,
		"":        0,
	}
	for in, want := range cases {
		if got := parseBytes(in); got != want {
			t.Errorf("parseBytes(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestParseTopNodes(t *testing.T) {
	out := "umkim-hub   145m   4%   1234Mi   8%\n" +
		"dev-thin-ha1   62m   2%   512Mi   3%\n"
	m, err := parseTopNodes(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 2 {
		t.Fatalf("got %d nodes, want 2", len(m))
	}
	hub := m["umkim-hub"]
	if hub.CPUMillis != 145 || hub.MemBytes != 1234<<20 {
		t.Errorf("hub = %+v", hub)
	}
	if _, err := parseTopNodes("\n"); err == nil {
		t.Fatal("expected an error for empty metrics")
	}
}

func TestParseTopPodsLimit(t *testing.T) {
	out := "media radarr   12m   900Mi\n" +
		"media sonarr   10m   700Mi\n" +
		"umkim-thin umkim-thin-console   5m   40Mi\n"
	pods := parseTopPods(out, 2)
	if len(pods) != 2 {
		t.Fatalf("got %d pods, want 2", len(pods))
	}
	if pods[0].Namespace != "media" || pods[0].Name != "radarr" || pods[0].MemBytes != 900<<20 {
		t.Errorf("first pod = %+v", pods[0])
	}
	if pods[1].Name != "sonarr" {
		t.Errorf("second pod = %+v", pods[1])
	}
}

func TestAttachNodeUsageUsesAllocatable(t *testing.T) {
	nodes := []clusterNode{{Name: "a", CPUAllocatableMillis: 4000, MemAllocatableBytes: 8 << 30}}
	attachNodeUsage(nodes, map[string]nodeUsage{"a": {CPUMillis: 1000, MemBytes: 2 << 30}})
	if nodes[0].Usage == nil {
		t.Fatal("no usage attached")
	}
	if got := nodes[0].Usage.CPUPercent; got != 25 {
		t.Errorf("cpu percent = %v, want 25", got)
	}
	if got := nodes[0].Usage.MemPercent; got != 25 {
		t.Errorf("mem percent = %v, want 25", got)
	}
}

func TestLonghornAttention(t *testing.T) {
	cases := []struct {
		state, robustness string
		want              bool
	}{
		{"attached", "healthy", false},
		{"attached", "degraded", true},
		{"attached", "faulted", true},
		{"detached", "unknown", false},
		{"", "unknown", false},
		{"attached", "unknown", true},
		{"", "", false},
	}
	for _, c := range cases {
		if got := longhornAttention(c.state, c.robustness); got != c.want {
			t.Errorf("longhornAttention(%q, %q) = %v, want %v", c.state, c.robustness, got, c.want)
		}
	}
}

func TestParseLonghornDisks(t *testing.T) {
	raw := `{"items":[
	  {"metadata":{"name":"node1"},"status":{"diskStatus":{
	    "default-disk-abc":{"storageMaximum":107374182400,"storageAvailable":75161927680}}}},
	  {"metadata":{"name":"node2"},"status":{"diskStatus":{
	    "default-disk-def":{"storageMaximum":107374182400,"storageAvailable":107374182400}}}}
	]}`
	disks, err := parseLonghornDisks(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(disks) != 2 {
		t.Fatalf("got %d disks, want 2", len(disks))
	}
	if disks[0].Used != 32212254720 {
		t.Errorf("node1 used = %d", disks[0].Used)
	}
	if disks[1].Used != 0 {
		t.Errorf("node2 used = %d", disks[1].Used)
	}
}

func TestSortDisksBySizeThenName(t *testing.T) {
	in := []diskUsage{
		{Name: "b", Size: 10},
		{Name: "a", Size: 20},
		{Name: "c", Size: 10},
	}
	out := sortDisks(in)
	if out[0].Name != "a" || out[1].Name != "b" || out[2].Name != "c" {
		t.Errorf("order = %v", out)
	}
}
