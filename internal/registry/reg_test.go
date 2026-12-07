package registry_test

import (
	"encoding/binary"
	"strings"
	"testing"

	"Cellar/internal/registry"
)

func dword(v uint32) registry.Value {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], v)
	return registry.Value{Type: 4, Data: b[:]}
}

func sz(s string) registry.Value {
	return registry.Value{Type: 1, Data: append([]byte(s), 0)}
}

func TestCanonicalRoundTripAndLifecycle(t *testing.T) {
	roots := []registry.Root{{Scope: registry.ScopeSystem, Path: `Software\RegistryTest`}}

	base := registry.New()
	base.Arch = "win64"
	kSettings := base.Key(`Software\RegistryTest\Settings`)
	kSettings.Values["Gain"] = dword(5)
	kSettings.Values["Path"] = sz(`C:\x`)
	base.Key(`Other\Untouched`).Values["K"] = dword(0)

	// Canonical dump -> parse must be idempotent with zero diff
	dumped1 := base.Dump()
	parsed1, err := registry.Parse(strings.NewReader(dumped1))
	if err != nil {
		t.Fatalf("parse dumped1: %v", err)
	}
	if parsed1.Dump() != dumped1 {
		t.Fatalf("canonical dump not idempotent")
	}

	d0 := registry.Diff(base, parsed1, roots, registry.ScopeSystem)
	if len(d0.AddedKeys) != 0 || len(d0.RemovedKeys) != 0 || len(d0.Changes) != 0 {
		t.Fatalf("expected empty diff against canonical copy, got %+v", d0)
	}

	// Simulate session changes: 1 modified value + 1 new key
	session, _ := registry.Parse(strings.NewReader(dumped1))
	session.Key(`Software\RegistryTest\Settings`).Values["Gain"] = dword(9)
	session.Key(`Software\RegistryTest\New`).Values["K"] = sz("v")

	d1 := registry.Diff(base, session, roots, registry.ScopeSystem)
	if len(d1.AddedKeys) != 1 || len(d1.Changes) != 1 || len(d1.RemovedKeys) != 0 {
		t.Fatalf("unexpected session diff: %+v", d1)
	}

	// Fold keeps only declared roots
	frag, _ := registry.Fold(base, session, roots, registry.ScopeSystem)
	if _, ok := frag.Keys[`Other\Untouched`]; ok {
		t.Fatalf("fold leaked out-of-root key")
	}
	if len(frag.Keys) != 2 {
		t.Fatalf("expected 2 keys in folded fragment, got %d", len(frag.Keys))
	}

	// Merge into fresh prefix restores app values
	fresh := registry.New()
	rebuilt := registry.MergeInto(frag, fresh, roots, registry.ScopeSystem)
	gotGain, ok := rebuilt.GetValue(`Software\RegistryTest\Settings`, "Gain")
	if !ok || !gotGain.Equal(dword(9)) {
		t.Fatalf("merge did not restore Gain=9: got %+v", gotGain)
	}

	// Dirty prefix with undeclared key under root gets cleaned up
	dirty, _ := registry.Parse(strings.NewReader(rebuilt.Dump()))
	dirty.Key(`Software\RegistryTest\Junk`).Values["Z"] = dword(0)
	plan := registry.PlanMerge(frag, dirty, roots, registry.ScopeSystem)
	if len(plan.DeleteKeys) != 1 || plan.DeleteKeys[0] != `Software\RegistryTest\Junk` {
		t.Fatalf("expected Junk key in delete plan, got %+v", plan.DeleteKeys)
	}

	restored := registry.MergeInto(frag, dirty, roots, registry.ScopeSystem)
	d2 := registry.Diff(frag, restored, roots, registry.ScopeSystem)
	if len(d2.AddedKeys) != 0 || len(d2.RemovedKeys) != 0 || len(d2.Changes) != 0 {
		t.Fatalf("post-merge prefix does not match canonical fragment: %+v", d2)
	}
}
