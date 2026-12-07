package registry_test

import (
	"strings"
	"testing"

	"Cellar/internal/registry"
)

func TestParseRoots(t *testing.T) {
	cases := []struct {
		name  string
		specs []string
		want  []registry.Root
	}{
		{
			name:  "system path",
			specs: []string{"HKLM/Software/App"},
			want:  []registry.Root{{Scope: registry.ScopeSystem, Path: `Software\App`}},
		},
		{
			name:  "user path",
			specs: []string{"HKCU/Software/App"},
			want:  []registry.Root{{Scope: registry.ScopeUser, Path: `Software\App`}},
		},
		{
			name:  "long hive name and trailing slash",
			specs: []string{"HKEY_LOCAL_MACHINE/Software/App/"},
			want:  []registry.Root{{Scope: registry.ScopeSystem, Path: `Software\App`}},
		},
		{
			name:  "comma separated in one flag",
			specs: []string{"HKLM/Software/A,HKLM/Software/B"},
			want: []registry.Root{
				{Scope: registry.ScopeSystem, Path: `Software\A`},
				{Scope: registry.ScopeSystem, Path: `Software\B`},
			},
		},
		{
			name:  "whole hive",
			specs: []string{"HKLM"},
			want:  []registry.Root{{Scope: registry.ScopeSystem, Path: ""}},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := registry.ParseRoots(c.specs)
			if err != nil {
				t.Fatalf("ParseRoots(%v): %v", c.specs, err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %d roots, want %d: %+v", len(got), len(c.want), got)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Errorf("root %d = %+v, want %+v", i, got[i], c.want[i])
				}
			}
		})
	}
}

func TestParseRootsErrors(t *testing.T) {
	cases := map[string][]string{
		"no roots":        nil,
		"empty specs":     {""},
		"missing hive":    {`Software\App`},
		"unknown hive":    {"HKXX/Software/App"},
		"only separators": {"/", ","},
	}
	for name, specs := range cases {
		if _, err := registry.ParseRoots(specs); err == nil {
			t.Errorf("%s: expected error, got none", name)
		}
	}
}

func TestUnder(t *testing.T) {
	// no whole-hive root here: that would match everything by design, and it is
	// covered separately by TestUnderWholeHiveRoot
	roots := []registry.Root{
		{Scope: registry.ScopeSystem, Path: `Software\App`},
		{Scope: registry.ScopeUser, Path: `Software\User`},
	}
	cases := []struct {
		key   string
		scope registry.Scope
		want  bool
	}{
		{`Software\App`, registry.ScopeSystem, true},
		{`Software\App\Settings`, registry.ScopeSystem, true},
		// a sibling that merely shares a prefix must not match
		{`Software\AppX`, registry.ScopeSystem, false},
		{`Software\AppX\Sub`, registry.ScopeSystem, false},
		{`Software\User`, registry.ScopeSystem, false},
		{`Software\User`, registry.ScopeUser, true},
		{`Anything\At\All`, registry.ScopeUser, false},
	}
	for _, c := range cases {
		if got := registry.Under(c.key, roots, c.scope); got != c.want {
			t.Errorf("Under(%q, %s) = %v, want %v", c.key, c.scope, got, c.want)
		}
	}
}

func TestUnderWholeHiveRoot(t *testing.T) {
	roots := []registry.Root{{Scope: registry.ScopeSystem, Path: ""}}
	if !registry.Under(`Whatever\Deep`, roots, registry.ScopeSystem) {
		t.Fatal("empty root path must match every system key")
	}
	if registry.Under(`Whatever\Deep`, roots, registry.ScopeUser) {
		t.Fatal("a system root must not match a user key")
	}
}

func TestRequireScope(t *testing.T) {
	systemOnly := []registry.Root{{Scope: registry.ScopeSystem, Path: `Software\A`}}
	if err := registry.RequireScope(systemOnly, registry.ScopeSystem, "system.reg"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	mixed := []registry.Root{
		{Scope: registry.ScopeSystem, Path: `Software\A`},
		{Scope: registry.ScopeUser, Path: `Software\B`},
	}
	err := registry.RequireScope(mixed, registry.ScopeSystem, "system.reg")
	if err == nil {
		t.Fatal("expected an error for mixed scopes")
	}
	if !strings.Contains(err.Error(), "system.reg") || !strings.Contains(err.Error(), "user") {
		t.Fatalf("error should name the file and the offending scope: %v", err)
	}
}

// buildReg is a small constructor so the op tests read like data, not plumbing.
func buildReg(t *testing.T, arch string, keys map[string]map[string]registry.Value) *registry.Reg {
	t.Helper()
	reg := registry.New()
	reg.Arch = arch
	for key, values := range keys {
		k := reg.Key(key)
		for name, v := range values {
			k.Values[name] = v
		}
	}
	return reg
}

func TestDiffKinds(t *testing.T) {
	roots := []registry.Root{{Scope: registry.ScopeSystem, Path: `Software\App`}}

	a := buildReg(t, "win64", map[string]map[string]registry.Value{
		`Software\App`: {
			"Same":    sz("x"),
			"Changed": dword(1),
			"Deleted": dword(2),
			"":        sz("default"),
		},
		`Software\Outside`: {"Ignored": dword(9)},
	})
	b := buildReg(t, "win64", map[string]map[string]registry.Value{
		`Software\App`: {
			"Same":    sz("x"),
			"Changed": dword(3),
			"Added":   dword(4),
			"":        sz("default"),
		},
		`Software\App\Child`: {"New": dword(5)},
		`Software\Outside`:   {"Ignored": dword(10)},
	})

	d := registry.Diff(a, b, roots, registry.ScopeSystem)

	if len(d.AddedKeys) != 1 || d.AddedKeys[0] != `Software\App\Child` {
		t.Errorf("added keys = %v", d.AddedKeys)
	}
	if len(d.RemovedKeys) != 0 {
		t.Errorf("removed keys = %v, want none", d.RemovedKeys)
	}

	kinds := map[string]registry.ChangeKind{}
	for _, ch := range d.Changes {
		kinds[ch.Name] = ch.Kind
	}
	if kinds["Changed"] != registry.ChangeChanged {
		t.Errorf("Changed kind = %q", kinds["Changed"])
	}
	if kinds["Added"] != registry.ChangeAdded {
		t.Errorf("Added kind = %q", kinds["Added"])
	}
	if kinds["Deleted"] != registry.ChangeRemoved {
		t.Errorf("Deleted kind = %q", kinds["Deleted"])
	}
	if _, ok := kinds["Same"]; ok {
		t.Error("unchanged value reported as a change")
	}
	if _, ok := kinds["Ignored"]; ok {
		t.Error("change outside the roots was reported")
	}
}

func TestDiffDetectsAttributeChange(t *testing.T) {
	roots := []registry.Root{{Scope: registry.ScopeSystem, Path: `Software\App`}}
	a := buildReg(t, "win64", map[string]map[string]registry.Value{`Software\App`: {"v": dword(1)}})
	b := buildReg(t, "win64", map[string]map[string]registry.Value{`Software\App`: {"v": dword(1)}})
	b.Key(`Software\App`).Attrs["class"] = `"abc"`

	d := registry.Diff(a, b, roots, registry.ScopeSystem)
	if len(d.Changes) != 1 || d.Changes[0].Kind != registry.ChangeAttr || d.Changes[0].Name != "#class" {
		t.Fatalf("attribute change not reported: %+v", d.Changes)
	}
}

func TestFoldKeepsOnlyRootsAndInheritsArch(t *testing.T) {
	roots := []registry.Root{{Scope: registry.ScopeSystem, Path: `Software\App`}}

	base := buildReg(t, "win64", map[string]map[string]registry.Value{
		`Software\App`:     {"Old": dword(1)},
		`Software\Outside`: {"Keep": dword(1)},
	})
	cur := buildReg(t, "", map[string]map[string]registry.Value{
		`Software\App`:     {"Old": dword(1), "New": sz("v")},
		`Software\Outside`: {"Changed": dword(2)},
	})

	frag, _ := registry.Fold(base, cur, roots, registry.ScopeSystem)

	if frag.Arch != "win64" {
		t.Errorf("fold did not inherit arch from the baseline: %q", frag.Arch)
	}
	if _, leaked := frag.Keys[`Software\Outside`]; leaked {
		t.Error("fold kept a key outside the roots")
	}
	if got, ok := frag.GetValue(`Software\App`, "New"); !ok || string(got.Data) != "v\x00" {
		t.Errorf("fold lost the new value: %+v", got)
	}
}

func TestPlanMergeThenMergeIntoRestoresFragment(t *testing.T) {
	roots := []registry.Root{{Scope: registry.ScopeSystem, Path: `Software\App`}}

	frag := buildReg(t, "win64", map[string]map[string]registry.Value{
		`Software\App`:       {"Gain": dword(9)},
		`Software\App\Sub`:   {"K": sz("v")},
		`Software\Unrelated`: {"NotMine": dword(1)},
	})
	prefix := buildReg(t, "win64", map[string]map[string]registry.Value{
		`Software\App`:         {"Gain": dword(1), "Junk": dword(2)},
		`Software\App\JunkKey`: {"J": dword(3)},
		`Software\Keep`:        {"Kept": dword(4)},
	})

	plan := registry.PlanMerge(frag, prefix, roots, registry.ScopeSystem)

	if len(plan.DeleteKeys) != 1 || plan.DeleteKeys[0] != `Software\App\JunkKey` {
		t.Errorf("delete keys = %v", plan.DeleteKeys)
	}
	if len(plan.DeleteValues) != 1 || plan.DeleteValues[0].Name != "Junk" {
		t.Errorf("delete values = %v", plan.DeleteValues)
	}
	var wrote []string
	for _, w := range plan.WriteValues {
		wrote = append(wrote, w.Key+"::"+w.Name)
	}
	if !contains(wrote, `Software\App::Gain`) || !contains(wrote, `Software\App\Sub::K`) {
		t.Errorf("write values = %v", wrote)
	}

	merged := registry.MergeInto(frag, prefix, roots, registry.ScopeSystem)

	// the fragment's values must now be authoritative under its roots
	if d := registry.Diff(frag, merged, roots, registry.ScopeSystem); len(d.AddedKeys)+len(d.RemovedKeys)+len(d.Changes) != 0 {
		t.Errorf("merge did not converge to the fragment: %+v", d)
	}
	// and nothing outside the roots may be dropped
	if _, ok := merged.GetValue(`Software\Keep`, "Kept"); !ok {
		t.Error("merge dropped a key outside the roots")
	}
	if _, ok := merged.GetValue(`Software\Unrelated`, "NotMine"); ok {
		t.Error("merge wrote a key from the fragment's own out-of-root area")
	}
}

func TestAbsorbIsAdditiveAcrossSessions(t *testing.T) {
	// Session 1 writes Licence; session 2's hive holds ONLY its own write, so a
	// replace-instead-of-merge would lose Licence. This is the bug that shipped
	// once in the shell version.
	base := buildReg(t, "win64", map[string]map[string]registry.Value{
		`Software\App`: {"Preset": dword(1)},
	})
	s1 := buildReg(t, "win64", map[string]map[string]registry.Value{
		`Software\App`: {"Preset": dword(1), "Licence": sz("ABC-123")},
	})
	s2 := buildReg(t, "win64", map[string]map[string]registry.Value{
		`Software\App`: {"Preset": dword(1), "Patch": sz("v2")},
	})

	frag := registry.New()
	frag.Arch = "win64"

	st1 := registry.Absorb(base, s1, frag, nil)
	if st1.Values == 0 {
		t.Fatalf("first session absorbed nothing: %+v", st1)
	}
	st2 := registry.Absorb(base, s2, frag, nil)
	if st2.Values == 0 {
		t.Fatalf("second session absorbed nothing: %+v", st2)
	}

	if _, ok := frag.GetValue(`Software\App`, "Licence"); !ok {
		t.Fatal("second session wiped the first session's value")
	}
	if _, ok := frag.GetValue(`Software\App`, "Patch"); !ok {
		t.Fatal("second session's value missing")
	}
	if _, ok := frag.GetValue(`Software\App`, "Preset"); ok {
		t.Fatal("absorb recorded a value that predates the baseline")
	}
}

func TestAbsorbFiltersIgnoredSubtrees(t *testing.T) {
	base := buildReg(t, "win64", map[string]map[string]registry.Value{
		`Software\App`: {"v": dword(1)},
	})
	session := buildReg(t, "win64", map[string]map[string]registry.Value{
		`Software\App`:         {"v": dword(2)},
		`Software\Wine\Fonts`:  {"Noise": dword(1)},
		`Volatile Environment`: {"SESSIONNAME": sz("x")},
		`Software\Microsoft\Windows\CurrentVersion\Explorer`: {"Noise": dword(1)},
	})

	frag := registry.New()
	stats := registry.Absorb(base, session, frag, registry.DefaultIgnores)

	if _, ok := frag.Keys[`Software\Wine\Fonts`]; ok {
		t.Error("Software\\Wine subtree was not filtered")
	}
	if _, ok := frag.Keys["Volatile Environment"]; ok {
		t.Error("Volatile Environment was not filtered")
	}
	if _, ok := frag.Keys[`Software\Microsoft\Windows\CurrentVersion\Explorer`]; ok {
		t.Error("Explorer subtree was not filtered")
	}
	if stats.Ignored == 0 {
		t.Error("ignored counter stayed at zero")
	}
	if _, ok := frag.GetValue(`Software\App`, "v"); !ok {
		t.Error("legitimate change was dropped along with the noise")
	}
}

func TestAbsorbRemovesKeysDroppedInSession(t *testing.T) {
	base := buildReg(t, "win64", map[string]map[string]registry.Value{
		`Software\App`:     {"v": dword(1)},
		`Software\App\Sub`: {"x": dword(1)},
	})
	session := buildReg(t, "win64", map[string]map[string]registry.Value{
		`Software\App`: {"v": dword(1)},
	})

	frag := buildReg(t, "win64", map[string]map[string]registry.Value{
		`Software\App\Sub`: {"x": dword(1)},
	})

	stats := registry.Absorb(base, session, frag, registry.DefaultIgnores)
	if _, ok := frag.Keys[`Software\App\Sub`]; ok {
		t.Fatal("key removed during the session survived in the fragment")
	}
	if stats.KeysRemoved != 1 {
		t.Fatalf("KeysRemoved = %d, want 1", stats.KeysRemoved)
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// Seeding must add what the fragment mentions and leave the rest of the hive
// alone. MergeInto does the opposite by design; using it here deleted 70 keys
// and 1582 values from a real user.reg during compose.
func TestSeedNeverDeletes(t *testing.T) {
	prefix := registry.New()
	prefix.Arch = "win64"
	prefix.Key(`Software\Existing`).Values["keep"] = sz("yes")
	prefix.Key(`Software\Existing\Nested`).Values["also"] = sz("yes")
	prefix.Key(`Other\Unrelated`).Values["x"] = dword(1)

	fragment := registry.New()
	fragment.Arch = "win64"
	fragment.Key(`Software\Existing`).Values["new"] = sz("added")

	roots, err := registry.ParseRoots([]string{"HKCU"})
	if err != nil {
		t.Fatal(err)
	}
	merged := registry.Seed(fragment, prefix, roots, registry.ScopeUser)

	for _, key := range []string{`Software\Existing`, `Software\Existing\Nested`, `Other\Unrelated`} {
		if _, ok := merged.Keys[key]; !ok {
			t.Errorf("Seed dropped key %q", key)
		}
	}
	if got := merged.Keys[`Software\Existing`].Values["keep"]; string(got.Data) != "yes\x00" {
		t.Errorf("Seed dropped an existing value: %+v", got)
	}
	if got := merged.Keys[`Software\Existing`].Values["new"]; string(got.Data) != "added\x00" {
		t.Errorf("Seed did not write the fragment value: %+v", got)
	}
}

func TestPlanSeedAsksForNoDeletions(t *testing.T) {
	prefix := registry.New()
	prefix.Arch = "win64"
	prefix.Key(`Software\Other`).Values["gone"] = sz("x")

	fragment := registry.New()
	fragment.Arch = "win64"
	fragment.Key(`Software\Mine`).Values["v"] = sz("1")

	roots, err := registry.ParseRoots([]string{"HKCU"})
	if err != nil {
		t.Fatal(err)
	}
	plan := registry.PlanSeed(fragment, prefix, roots, registry.ScopeUser)
	if len(plan.DeleteKeys) != 0 || len(plan.DeleteValues) != 0 {
		t.Errorf("PlanSeed proposed deletions: %+v", plan)
	}
	if len(plan.WriteValues) != 1 {
		t.Errorf("PlanSeed should write the one fragment value, got %+v", plan.WriteValues)
	}

	// the destructive plan stays available, explicitly
	if prune := registry.PlanMerge(fragment, prefix, roots, registry.ScopeUser); len(prune.DeleteKeys) != 1 {
		t.Errorf("PlanMerge should still propose the deletion for --prune, got %+v", prune)
	}
}
