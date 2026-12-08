package app

import (
	"strings"
	"testing"
)

func TestParseVolumesReportsSizeAndResizeState(t *testing.T) {
	raw := `{"items":[
	  {"metadata":{"name":"homebox-data"},
	   "spec":{"storageClassName":"longhorn-rwo","accessModes":["ReadWriteOnce"],"volumeName":"pvc-1",
	    "resources":{"requests":{"storage":"5Gi"}}},
	   "status":{"phase":"Bound","capacity":{"storage":"5Gi"},
	    "conditions":[{"type":"Resizing","status":"True","message":"Waiting for the filesystem resize"}]}},
	  {"metadata":{"name":"cache"},
	   "spec":{"storageClassName":"local-path","accessModes":["ReadWriteOnce"]},
	   "status":{"phase":"Pending","capacity":{}}}
	]}`
	volumes, err := parseVolumes(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(volumes) != 2 {
		t.Fatalf("volumes = %d, want 2", len(volumes))
	}
	v := volumes[0]
	if v.Name != "homebox-data" || v.Requested != "5Gi" || v.Capacity != "5Gi" || v.Phase != "Bound" {
		t.Fatalf("unexpected volume: %+v", v)
	}
	if !v.ResizePending || v.ResizeError == "" {
		t.Fatalf("resize state not reported: %+v", v)
	}
	if volumes[1].ResizePending {
		t.Fatalf("pending claim reported as resizing: %+v", volumes[1])
	}
}

func TestParseStorageClassesExpansion(t *testing.T) {
	raw := `{"items":[
	  {"metadata":{"name":"longhorn-rwo"},"provisioner":"driver.longhorn.io","allowVolumeExpansion":true},
	  {"metadata":{"name":"local-path"},"provisioner":"rancher.io/local-path"}
	]}`
	classes, err := parseStorageClasses(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for _, c := range classes {
		switch c.Name {
		case "longhorn-rwo":
			if !c.AllowExpansion {
				t.Fatalf("longhorn class should allow expansion")
			}
		case "local-path":
			if c.AllowExpansion {
				t.Fatalf("local-path class must not allow expansion")
			}
		}
	}
}

func TestVolumeNameAndSizeValidation(t *testing.T) {
	// These are the guards ExpandVolume relies on before it shells out.
	for _, name := range []string{"", "-bad", "Bad_Name", "a/b"} {
		if pvcNameRE.MatchString(name) {
			t.Fatalf("claim name %q should be rejected", name)
		}
	}
	for _, size := range []string{"", "-1Gi", "8GB!", "abc"} {
		if sizeRE.MatchString(strings.TrimSpace(size)) {
			t.Fatalf("size %q should be rejected", size)
		}
	}
	for _, size := range []string{"5Gi", "8Gi", "1.5Ti", "500Mi"} {
		if !sizeRE.MatchString(size) {
			t.Fatalf("size %q should be accepted", size)
		}
	}
}
