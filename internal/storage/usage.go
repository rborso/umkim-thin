package storage

import (
	"strconv"
	"strings"
)

// Usage is one mounted filesystem's capacity as reported by df.
type Usage struct {
	Source     string `json:"source,omitempty"`
	Mountpoint string `json:"mountpoint"`
	FSType     string `json:"fstype,omitempty"`
	Size       uint64 `json:"size"`
	Used       uint64 `json:"used"`
	Avail      uint64 `json:"avail"`
}

// Usage reports capacity for the host's real filesystems. It is read-only and
// exists so the console can show disk pressure without a monitoring stack. It
// skips pseudo filesystems (tmpfs, overlay, proc, sysfs, ...) so the list
// matches what an operator sees with `df -h`.
func (c *Config) Usage() ([]Usage, error) {
	// A stale NFS mount makes df exit non-zero while still printing the other
	// filesystems; keep those rows rather than failing the whole read.
	out, err := c.command("df", "-B1", "--output=source,target,fstype,size,used,avail")
	us := ParseUsage(out)
	if len(us) == 0 && err != nil {
		return nil, err
	}
	return us, nil
}

// ParseUsage reads the `df --output` table. It is separate from Usage so the
// parsing can be tested without a host.
func ParseUsage(out string) []Usage {
	var us []Usage
	for i, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || i == 0 {
			continue
		}
		fields := strings.Fields(line)
		// source target fstype size used avail
		if len(fields) < 6 {
			continue
		}
		fstype := fields[2]
		if pseudoFS[fstype] {
			continue
		}
		// kubelet bind-mounts each PVC inside its pod directory; those rows
		// duplicate the underlying filesystem and add a generated path.
		if strings.HasPrefix(fields[1], "/var/lib/kubelet/") {
			continue
		}
		size, err := strconv.ParseUint(fields[3], 10, 64)
		if err != nil {
			continue
		}
		used, err := strconv.ParseUint(fields[4], 10, 64)
		if err != nil {
			continue
		}
		avail, err := strconv.ParseUint(fields[5], 10, 64)
		if err != nil {
			continue
		}
		us = append(us, Usage{
			Source: fields[0], Mountpoint: fields[1], FSType: fstype,
			Size: size, Used: used, Avail: avail,
		})
	}
	return us
}

var pseudoFS = map[string]bool{
	"autofs": true, "bpf": true, "cgroup": true, "cgroup2": true,
	"configfs": true, "debugfs": true, "devpts": true, "devtmpfs": true,
	"efivarfs": true, "fusectl": true, "hugetlbfs": true, "mqueue": true,
	"nsfs": true, "overlay": true, "proc": true, "pstore": true,
	"ramfs": true, "securityfs": true, "squashfs": true, "sysfs": true,
	"tmpfs": true, "tracefs": true,
}
