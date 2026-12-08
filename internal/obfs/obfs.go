// Package obfs serves an NT object manager snapshot as a read-only filesystem.
//
// The namespace is not a filesystem and wineserver holds it in its own memory, so
// this is a projection, not a mount of anything: directory objects become
// directories, symbolic links become symlinks whose targets are the NT paths they
// point at, and every other object (mutants, events, sections, devices) becomes a
// zero-length-byte file that answers with a summary when read.
//
// It is read-only on purpose. Nothing here writes to a prefix, and nothing here
// lets a caller reach drive_c: the view is of the object manager, not of the disk.
package obfs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"Cellar/internal/ntobjects"
)

// syscallError is go-fuse's error type, spelled out so the signatures read.
type syscallError = syscall.Errno

// Source supplies snapshots. The filesystem calls it at most once per TTL.
type Source interface {
	Snapshot() (*ntobjects.Snapshot, error)
}

// staticSource serves one snapshot forever, used by tests and by a mount that
// was handed data directly.
type staticSource struct{ snap *ntobjects.Snapshot }

func (s staticSource) Snapshot() (*ntobjects.Snapshot, error) { return s.snap, nil }

// StaticSource wraps a snapshot as a Source.
func StaticSource(snap *ntobjects.Snapshot) Source { return staticSource{snap: snap} }

type options struct {
	ttl time.Duration
}

// Serve mounts the namespace at mountpoint and returns the server. The caller
// keeps the server alive (Wait) and unmounts it.
func Serve(src Source, mountpoint string, ttl time.Duration) (*fuse.Server, error) {
	root := &node{root: newCache(src, ttl)}
	opts := &fs.Options{
		MountOptions: fuse.MountOptions{
			FsName:        "cellar-ob",
			Name:          "cellar.ob",
			Options:       []string{"ro", "subtype=cellar.ob"},
			DisableXAttrs: true,
			Debug:         false,
		},
		NullPermissions: true,
	}
	server, err := fs.Mount(mountpoint, root, opts)
	if err != nil {
		return nil, fmt.Errorf("mount %s: %w", mountpoint, err)
	}
	return server, nil
}

// cache holds the current snapshot and refreshes it lazily.
type cache struct {
	src     Source
	ttl     time.Duration
	mu      sync.Mutex
	snap    *ntobjects.Snapshot
	loaded  time.Time
	lastErr error
}

func newCache(src Source, ttl time.Duration) *cache {
	if ttl <= 0 {
		ttl = 500 * time.Millisecond
	}
	return &cache{src: src, ttl: ttl}
}

func (c *cache) get() *ntobjects.Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.snap != nil && time.Since(c.loaded) < c.ttl {
		return c.snap
	}
	snap, err := c.src.Snapshot()
	if err != nil {
		c.lastErr = err
		if c.snap == nil {
			c.snap = ntobjects.NewSnapshot([]ntobjects.Object{{Path: `\`, Type: "Directory"}})
			c.snap.Err = err
		}
		return c.snap
	}
	c.snap = snap
	c.lastErr = nil
	c.loaded = time.Now()
	return c.snap
}

// node is one entry in the view. Every node knows its NT path, and finds its own
// children in the snapshot, so the tree costs nothing to keep in memory.
type node struct {
	fs.Inode
	root *cache
	nt   string
	obj  ntobjects.Object
}

func (n *node) ntPath() string {
	if n.nt != "" {
		return n.nt
	}
	return `\`
}

// Readdir and Lookup are all the tree needs: children come from the snapshot.

func (n *node) Readdir(_ context.Context) (fs.DirStream, syscallError) {
	snap := n.root.get()
	children := snap.Children(n.ntPath())

	entries := make([]fuse.DirEntry, 0, len(children)+1)
	if n.ntPath() == `\` && snap.Err != nil {
		// Say why the view is thin rather than looking like an empty namespace.
		entries = append(entries, fuse.DirEntry{Name: ".offline", Mode: fuse.S_IFREG})
	}
	for _, child := range children {
		mode := uint32(fuse.S_IFREG)
		switch {
		case child.IsDir():
			mode = fuse.S_IFDIR
		case child.IsLink():
			mode = fuse.S_IFLNK
		}
		if child.Path == n.ntPath() {
			continue // the root is not its own child
		}
		entries = append(entries, fuse.DirEntry{Name: EscapeName(child.Name()), Mode: mode})
	}
	return fs.NewListDirStream(entries), 0
}

func (n *node) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscallError) {
	snap := n.root.get()
	ntPath := joinNT(n.ntPath(), UnescapeName(name))

	if name == ".offline" && n.ntPath() == `\` && snap.Err != nil {
		child := &file{content: offlineNote(snap.Err)}
		return n.NewInode(ctx, child, fs.StableAttr{Mode: fuse.S_IFREG}), 0
	}

	obj, ok := snap.Lookup(ntPath)
	if !ok {
		return nil, syscall.ENOENT
	}

	switch {
	case obj.IsDir():
		child := &node{root: n.root, nt: ntPath, obj: obj}
		return n.NewInode(ctx, child, fs.StableAttr{Mode: fuse.S_IFDIR}), 0
	case obj.IsLink():
		child := &link{target: LinkTarget(snap, obj)}
		return n.NewInode(ctx, child, fs.StableAttr{Mode: fuse.S_IFLNK}), 0
	default:
		child := &file{content: Summary(snap, obj)}
		return n.NewInode(ctx, child, fs.StableAttr{Mode: fuse.S_IFREG}), 0
	}
}

// Getattr gives the root its mode; the inode type comes from StableAttr.
func (n *node) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscallError {
	out.Mode = 0o555
	return 0
}

// link is a symbolic link object. Its target is an NT path, so the link dangles
// as far as the host is concerned — which is correct: the target lives in a
// namespace this filesystem only projects the shape of.
type link struct {
	fs.Inode
	target string
}

func (l *link) Readlink(_ context.Context) ([]byte, syscallError) {
	return []byte(l.target), 0
}

func (l *link) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscallError {
	out.Mode = 0o777
	return 0
}

// file is any object that is not a directory or a link: a mutant, an event, a
// section, a device. Reading it returns the summary.
type file struct {
	fs.Inode
	content string
}

func (f *file) Open(_ context.Context, _ uint32) (fs.FileHandle, uint32, syscallError) {
	return nil, fuse.FOPEN_KEEP_CACHE, 0
}

func (f *file) Read(_ context.Context, _ fs.FileHandle, dest []byte, off int64) (fuse.ReadResult, syscallError) {
	body := []byte(f.content)
	if off >= int64(len(body)) {
		return fuse.ReadResultData(nil), 0
	}
	return fuse.ReadResultData(body[off:]), 0
}

func (f *file) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscallError {
	out.Mode = 0o444
	out.Size = uint64(len(f.content))
	return 0
}

// Summary is what a leaf object answers when read: what it is, where it lives,
// and which session owns it. TSV, like every other machine-readable surface here.
func Summary(snap *ntobjects.Snapshot, obj ntobjects.Object) string {
	var b strings.Builder
	fmt.Fprintf(&b, "nt_path\t%s\n", obj.Path)
	fmt.Fprintf(&b, "type\t%s\n", obj.Type)
	fmt.Fprintf(&b, "session\t%s\n", SessionOf(obj.Path))
	if obj.Target != "" {
		fmt.Fprintf(&b, "target\t%s\n", obj.Target)
	}
	if snap.Offline {
		b.WriteString("source\toffline\n")
	}
	return b.String()
}

// SessionOf names the session an object belongs to: the session number for
// \Sessions\<n>\..., "global" for the per-prefix \Sessions\BNOLINKS links, and
// "kernel" for the rest of the namespace.
func SessionOf(ntPath string) string {
	parts := strings.Split(strings.TrimPrefix(ntobjects.NormalizePath(ntPath), `\`), `\`)
	if len(parts) >= 2 && strings.EqualFold(parts[0], "Sessions") {
		return parts[1]
	}
	return "kernel"
}

// LinkTarget translates an NT link target into a path inside the mount, so that
// following it as far as the view goes works: \??\C: -> ../../Device/HarddiskVolume1
// style relative hops. The target may be outside the view, in which case the
// link dangles rather than lying about resolution.
func LinkTarget(snap *ntobjects.Snapshot, obj ntobjects.Object) string {
	if obj.Target == "" {
		return "."
	}
	// Offline drive letters carry a host path (read from dosdevices), not an NT
	// path. Those are shown as they are: they name something outside the view.
	if !strings.HasPrefix(obj.Target, `\`) {
		return obj.Target
	}

	from := ntobjects.NormalizePath(obj.Path)
	to := ntobjects.NormalizePath(obj.Target)

	// A volume mount point is written \??\C: -> \??\C:\, a link to itself with a
	// trailing separator. As a POSIX symlink that is a loop, so it stays raw and
	// dangles: the kernel resolves it with the mount manager, which we cannot do.
	if to == from && obj.Target != "" {
		return obj.Target
	}

	fromParts := splitNT(from)
	toParts := splitNT(to)

	// Relative link: climb out of the current directory, then descend to the target.
	depth := len(fromParts) - 1
	rel := strings.Repeat("../", depth) + strings.Join(toParts, "/")
	if rel == "" {
		return "."
	}
	return rel
}

func splitNT(ntPath string) []string {
	trimmed := strings.Trim(ntobjects.NormalizePath(ntPath), `\`)
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(trimmed, `\`)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, EscapeName(p))
	}
	return out
}

func joinNT(parent, name string) string {
	if parent == `\` {
		return `\` + name
	}
	return parent + `\` + name
}

// EscapeName makes an NT object name safe as one POSIX path component. `/` is the
// only character that has to move; NT names cannot contain the separator.
func EscapeName(name string) string {
	return strings.ReplaceAll(name, "/", "%2F")
}

// UnescapeName reverses EscapeName.
func UnescapeName(name string) string {
	return strings.ReplaceAll(name, "%2F", "/")
}

func offlineNote(err error) string {
	return fmt.Sprintf("nt_path\t\\\nsource\toffline\nso_what\twineserver could not be reached, so this is only what can be read from disk: the dosdevices drive letters and the registry roots\nerror\t%s\n", err)
}
