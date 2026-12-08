package obfs

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// Subtype is how a mount of this filesystem identifies itself in /proc/mounts.
const Subtype = "cellar.ob"

// Mounted reports whether mountpoint currently carries one of our mounts. The
// check reads /proc/mounts rather than trusting a pid file: a daemon that died
// leaves nothing mounted, and a mount that was unmounted elsewhere is not ours
// to clean up twice.
func Mounted(mountpoint string) bool {
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return false
	}
	defer f.Close()

	clean := strings.TrimSuffix(mountpoint, "/")
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 {
			continue
		}
		// fields[0] = source, [1] = mountpoint (octal-escaped), [2] = type,
		// [3] = options, where "subtype=" lands for FUSE mounts.
		if unescapeMount(fields[1]) != clean {
			continue
		}
		if fields[2] == "fuse."+Subtype || strings.Contains(fields[3], "subtype="+Subtype) {
			return true
		}
	}
	return false
}

// unescapeMount decodes the octal escapes /proc/mounts uses for spaces and tabs.
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			var v int
			ok := true
			for _, c := range s[i+1 : i+4] {
				if c < '0' || c > '7' {
					ok = false
					break
				}
				v = v*8 + int(c-'0')
			}
			if ok {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// Unmount detaches a mount, falling back to fusermount when the kernel refuses a
// plain umount (a mount owned by another user namespace needs the helper).
func Unmount(mountpoint string) error {
	if !Mounted(mountpoint) {
		return nil
	}
	if err := syscall.Unmount(mountpoint, syscall.MNT_DETACH); err == nil {
		return nil
	}
	// fusermount needs an entry in /etc/mtab, which a mount made through the
	// mount(2) syscall does not have; umount(8) is setuid and does not care.
	for _, attempt := range [][]string{
		{"fusermount3", "-u", mountpoint},
		{"fusermount", "-u", mountpoint},
		{"umount", mountpoint},
	} {
		path, err := exec.LookPath(attempt[0])
		if err != nil {
			continue
		}
		if err := exec.Command(path, attempt[1:]...).Run(); err == nil && !Mounted(mountpoint) {
			return nil
		}
	}
	if Mounted(mountpoint) {
		return errors.New("still mounted after umount and fusermount")
	}
	return nil
}

// MountedUnder returns the mountpoints under dir that carry our subtype.
func MountedUnder(dir string) []string {
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return nil
	}
	defer f.Close()

	prefix := strings.TrimSuffix(dir, "/") + "/"
	var found []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 {
			continue
		}
		mp := unescapeMount(fields[1])
		if !strings.HasPrefix(mp, prefix) {
			continue
		}
		if fields[2] == "fuse."+Subtype || strings.Contains(fields[3], "subtype="+Subtype) {
			found = append(found, mp)
		}
	}
	return found
}
