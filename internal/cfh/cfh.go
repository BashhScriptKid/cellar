// Package cfh is the Cellar File Hierarchy: the directories a pool is made of,
// as relative paths.
//
// It is a leaf package with no imports so that both the pool code and the test
// fixtures can agree on the list. Package-internal tests import testutil, so
// testutil cannot import Cellar/internal — and a second copy of this list in the
// fixtures is exactly the kind of drift this file exists to prevent.
package cfh

// Dirs are the pool's directories, relative to the pool root.
//
// "NT Objects" and "Profile" are here because they are part of the hierarchy, not
// because a feature happens to need them: an empty one says "no view is mounted"
// and "no shared home yet", which is different from the directory being absent.
var Dirs = []string{
	"Applications",
	"NT Objects",
	"Prefixes",
	"Prefixes/.manifests",
	"Profile",
	"Support",
	"Support/Applications",
	"Support/Applications/Internal",
	"Support/Applications/Protected",
	"Support/Applications/Private",
	"Support/Applications/Public",
	"Support/Applications/Registries",
	"Support/Cache",
	"Support/Fonts",
	"Support/Prefixes",
	"Support/Prefixes/Core",
	"Support/Prefixes/Libraries",
	"Support/Prefixes/Mounts",
	"Support/Prefixes/Profile",
	"Support/Prefixes/Registries",
	"System",
	"Unix",
	"User",
}
