package registry

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// DefaultIgnores lists Wine runtime subtrees regenerated on every boot/host.
var DefaultIgnores = []string{
	"Volatile Environment",
	`Software\Volatile Environment`,
	"Environment",
	"Control Panel",
	"Keyboard Layout",
	`Software\Wine`,
	`System\ControlSet001\Enum`,
	`Software\Microsoft\Windows\CurrentVersion\Explorer`,
	`Software\Microsoft\Windows\CurrentVersion\Fonts`,
	`Software\Microsoft\Windows NT\CurrentVersion\Fonts`,
}

// Root identifies a registry subtree under either HKLM (system) or HKCU (user).
type Root struct {
	Scope Scope
	Path  string // empty means whole hive
}

// ParseRoots parses CLI --root specs like "HKLM/Software/Paint.NET" or comma-separated lists.
func ParseRoots(specs []string) ([]Root, error) {
	var roots []Root
	for _, spec := range specs {
		for _, piece := range strings.Split(spec, ",") {
			piece = strings.Trim(strings.ReplaceAll(strings.TrimSpace(piece), "/", `\`), `\`)
			if piece == "" {
				continue
			}
			hk, rest, _ := strings.Cut(piece, `\`)
			var scope Scope
			switch strings.ToUpper(hk) {
			case "HKLM", "HKEY_LOCAL_MACHINE":
				scope = ScopeSystem
			case "HKCU", "HKEY_CURRENT_USER":
				scope = ScopeUser
			default:
				return nil, fmt.Errorf("root must start with HKLM/ or HKCU/: %q", piece)
			}
			roots = append(roots, Root{Scope: scope, Path: rest})
		}
	}
	if len(roots) == 0 {
		return nil, fmt.Errorf("at least one --root is required (e.g. HKLM/Software/Paint.NET)")
	}
	return roots, nil
}

// Under reports whether key falls inside any root matching scope.
func Under(key string, roots []Root, scope Scope) bool {
	for _, r := range roots {
		if r.Scope != scope {
			continue
		}
		if r.Path == "" || key == r.Path || strings.HasPrefix(key, r.Path+`\`) {
			return true
		}
	}
	return false
}

// RequireScope verifies that all roots target only the given hive scope.
func RequireScope(roots []Root, scope Scope, path string) error {
	others := map[Scope]bool{}
	for _, r := range roots {
		if r.Scope != scope {
			others[r.Scope] = true
		}
	}
	if len(others) > 0 {
		var list []string
		for s := range others {
			list = append(list, string(s))
		}
		slices.Sort(list)
		return fmt.Errorf("%s holds the %s hive; roots name %s", path, scope, strings.Join(list, ","))
	}
	return nil
}

type ChangeKind string

const (
	ChangeAdded   ChangeKind = "added"
	ChangeRemoved ChangeKind = "removed"
	ChangeChanged ChangeKind = "changed"
	ChangeAttr    ChangeKind = "attr"
)

type ValueChange struct {
	Key  string
	Name string
	Kind ChangeKind
	Old  Value
	New  Value
}

type DiffResult struct {
	AddedKeys   []string
	RemovedKeys []string
	Changes     []ValueChange
}

// Diff computes the semantic delta b - a constrained to roots and scope.
func Diff(a, b *Reg, roots []Root, scope Scope) DiffResult {
	selA := map[string]bool{}
	for k := range a.Keys {
		if Under(k, roots, scope) {
			selA[k] = true
		}
	}
	selB := map[string]bool{}
	for k := range b.Keys {
		if Under(k, roots, scope) {
			selB[k] = true
		}
	}

	var res DiffResult
	for k := range selB {
		if !selA[k] {
			res.AddedKeys = append(res.AddedKeys, k)
		}
	}
	for k := range selA {
		if !selB[k] {
			res.RemovedKeys = append(res.RemovedKeys, k)
		}
	}
	slices.Sort(res.AddedKeys)
	slices.Sort(res.RemovedKeys)

	var common []string
	for k := range selA {
		if selB[k] {
			common = append(common, k)
		}
	}
	slices.Sort(common)

	for _, key := range common {
		va := a.Keys[key].Values
		vb := b.Keys[key].Values

		nameSet := map[string]bool{}
		for n := range va {
			nameSet[n] = true
		}
		for n := range vb {
			nameSet[n] = true
		}
		names := make([]string, 0, len(nameSet))
		for n := range nameSet {
			names = append(names, n)
		}
		slices.SortFunc(names, compareValueNames)

		for _, name := range names {
			oldVal, hasOld := va[name]
			newVal, hasNew := vb[name]
			if hasOld && hasNew && oldVal.Equal(newVal) {
				continue
			}
			var kind ChangeKind
			switch {
			case !hasOld:
				kind = ChangeAdded
			case !hasNew:
				kind = ChangeRemoved
			default:
				kind = ChangeChanged
			}
			res.Changes = append(res.Changes, ValueChange{
				Key:  key,
				Name: name,
				Kind: kind,
				Old:  oldVal,
				New:  newVal,
			})
		}

		attrSet := map[string]bool{}
		for attr := range a.Keys[key].Attrs {
			if _, inB := b.Keys[key].Attrs[attr]; !inB {
				attrSet[attr] = true
			}
		}
		for attr := range b.Keys[key].Attrs {
			if _, inA := a.Keys[key].Attrs[attr]; !inA {
				attrSet[attr] = true
			}
		}
		attrs := make([]string, 0, len(attrSet))
		for attr := range attrSet {
			attrs = append(attrs, attr)
		}
		slices.Sort(attrs)
		for _, attr := range attrs {
			res.Changes = append(res.Changes, ValueChange{
				Key:  key,
				Name: "#" + attr,
				Kind: ChangeAttr,
			})
		}
	}

	return res
}

// Fold extracts the app-owned subtrees of current into a canonical fragment.
func Fold(baseline, current *Reg, roots []Root, scope Scope) (*Reg, DiffResult) {
	frag := New()
	frag.Arch = current.Arch
	if frag.Arch == "" {
		frag.Arch = baseline.Arch
	}

	d := Diff(baseline, current, roots, scope)

	keys := make([]string, 0, len(current.Keys))
	for k := range current.Keys {
		if Under(k, roots, scope) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)

	for _, key := range keys {
		src := current.Keys[key]
		dst := frag.Key(key)
		maps.Copy(dst.Attrs, src.Attrs)
		for n, v := range src.Values {
			dst.Values[n] = v.Clone()
		}
	}

	return frag, d
}

type ValueRef struct {
	Key  string
	Name string
}

type MergePlan struct {
	DeleteKeys   []string
	DeleteValues []ValueRef
	WriteValues  []ValueRef
}

// PlanMerge computes the mutations needed on prefix so roots match fragment.
func PlanMerge(fragment, prefix *Reg, roots []Root, scope Scope) MergePlan {
	var plan MergePlan

	fragKeys := map[string]bool{}
	for k := range fragment.Keys {
		if Under(k, roots, scope) {
			fragKeys[k] = true
		}
	}

	prefixKeys := make([]string, 0, len(prefix.Keys))
	for k := range prefix.Keys {
		prefixKeys = append(prefixKeys, k)
	}
	slices.Sort(prefixKeys)

	for _, key := range prefixKeys {
		if Under(key, roots, scope) && !fragKeys[key] {
			plan.DeleteKeys = append(plan.DeleteKeys, key)
		}
	}

	sortedFragKeys := make([]string, 0, len(fragKeys))
	for k := range fragKeys {
		sortedFragKeys = append(sortedFragKeys, k)
	}
	slices.Sort(sortedFragKeys)

	for _, key := range sortedFragKeys {
		fv := fragment.Keys[key].Values
		var pv map[string]Value
		if pk, ok := prefix.Keys[key]; ok {
			pv = pk.Values
		}

		var delNames []string
		for name := range pv {
			if _, ok := fv[name]; !ok {
				delNames = append(delNames, name)
			}
		}
		slices.SortFunc(delNames, compareValueNames)
		for _, name := range delNames {
			plan.DeleteValues = append(plan.DeleteValues, ValueRef{Key: key, Name: name})
		}

		var writeNames []string
		for name := range fv {
			writeNames = append(writeNames, name)
		}
		slices.SortFunc(writeNames, compareValueNames)
		for _, name := range writeNames {
			if cur, ok := pv[name]; !ok || !cur.Equal(fv[name]) {
				plan.WriteValues = append(plan.WriteValues, ValueRef{Key: key, Name: name})
			}
		}
	}

	return plan
}

// PlanSeed reports what Seed will write, and never asks for a deletion.
func PlanSeed(fragment, prefix *Reg, roots []Root, scope Scope) MergePlan {
	var plan MergePlan
	keys := make([]string, 0, len(fragment.Keys))
	for k := range fragment.Keys {
		if Under(k, roots, scope) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)

	for _, key := range keys {
		var pv map[string]Value
		if pk, ok := prefix.Keys[key]; ok {
			pv = pk.Values
		}
		names := make([]string, 0, len(fragment.Keys[key].Values))
		for name := range fragment.Keys[key].Values {
			names = append(names, name)
		}
		slices.SortFunc(names, compareValueNames)
		for _, name := range names {
			if cur, ok := pv[name]; !ok || !cur.Equal(fragment.Keys[key].Values[name]) {
				plan.WriteValues = append(plan.WriteValues, ValueRef{Key: key, Name: name})
			}
		}
	}
	return plan
}

// Seed writes everything fragment mentions into prefix and touches nothing else.
//
// This is the compose direction: a fragment says "my app needs these keys", and
// seeding must not have an opinion about the rest of the hive.
//
// MergeInto is not this. It makes the target match the fragment inside the given
// roots, deleting keys and values the fragment does not mention — right for
// `registry merge --prune`, wrong for seeding. Composing a real prefix with a
// one-key fragment deleted 70 keys and 1582 values from user.reg, which Wine
// then partly regenerated, so the damage only showed up in app state.
func Seed(fragment, prefix *Reg, roots []Root, scope Scope) *Reg {
	out := New()
	out.Arch = prefix.Arch
	if out.Arch == "" {
		out.Arch = fragment.Arch
	}

	for key, entry := range prefix.Keys {
		dst := out.Key(key)
		maps.Copy(dst.Attrs, entry.Attrs)
		for name, val := range entry.Values {
			dst.Values[name] = val.Clone()
		}
	}

	for key, entry := range fragment.Keys {
		if !Under(key, roots, scope) {
			continue
		}
		dst := out.Key(key)
		maps.Copy(dst.Attrs, entry.Attrs)
		for name, val := range entry.Values {
			dst.Values[name] = val.Clone()
		}
	}

	return out
}

// MergeInto returns a new Reg with fragment's declared roots enforced onto prefix.
func MergeInto(fragment, prefix *Reg, roots []Root, scope Scope) *Reg {
	out := New()
	out.Arch = prefix.Arch
	if out.Arch == "" {
		out.Arch = fragment.Arch
	}

	plan := PlanMerge(fragment, prefix, roots, scope)
	killKeys := make(map[string]bool, len(plan.DeleteKeys))
	for _, k := range plan.DeleteKeys {
		killKeys[k] = true
	}
	dropVals := make(map[ValueRef]bool, len(plan.DeleteValues))
	for _, ref := range plan.DeleteValues {
		dropVals[ref] = true
	}

	for key, entry := range prefix.Keys {
		if killKeys[key] {
			continue
		}
		dst := out.Key(key)
		maps.Copy(dst.Attrs, entry.Attrs)
		for name, val := range entry.Values {
			if !dropVals[ValueRef{Key: key, Name: name}] {
				dst.Values[name] = val.Clone()
			}
		}
	}

	for key, entry := range fragment.Keys {
		if !Under(key, roots, scope) {
			continue
		}
		dst := out.Key(key)
		maps.Copy(dst.Attrs, entry.Attrs)
		for name, val := range entry.Values {
			dst.Values[name] = val.Clone()
		}
	}

	return out
}

type AbsorbStats struct {
	KeysAdded   int
	KeysRemoved int
	Values      int
	Ignored     int
}

// Absorb folds (current - base) additively into fragment while filtering out ignored subtrees.
func Absorb(base, current, fragment *Reg, ignores []string) AbsorbStats {
	normIgnores := make([]string, 0, len(ignores))
	for _, ig := range ignores {
		if s := strings.TrimRight(strings.ToLower(ig), `\`); s != "" {
			normIgnores = append(normIgnores, s)
		}
	}

	isIgnored := func(key string) bool {
		kl := strings.ToLower(key)
		for _, ig := range normIgnores {
			if kl == ig || strings.HasPrefix(kl, ig+`\`) {
				return true
			}
		}
		return false
	}

	d := Diff(base, current, []Root{{Scope: ScopeSystem, Path: ""}}, ScopeSystem)
	var stats AbsorbStats

	for _, key := range d.AddedKeys {
		if isIgnored(key) {
			stats.Ignored++
			continue
		}
		dst := fragment.Key(key)
		src := current.Keys[key]
		maps.Copy(dst.Attrs, src.Attrs)
		for name, val := range src.Values {
			dst.Values[name] = val.Clone()
		}
		stats.KeysAdded++
	}

	for _, key := range d.RemovedKeys {
		if isIgnored(key) {
			stats.Ignored++
			continue
		}
		if _, ok := fragment.Keys[key]; ok {
			delete(fragment.Keys, key)
			stats.KeysRemoved++
		}
	}

	for _, ch := range d.Changes {
		if isIgnored(ch.Key) || ch.Kind == ChangeAttr {
			stats.Ignored++
			continue
		}
		dst := fragment.Key(ch.Key)
		if ch.Kind == ChangeRemoved {
			if _, ok := dst.Values[ch.Name]; ok {
				delete(dst.Values, ch.Name)
				stats.Values++
			}
		} else {
			dst.Values[ch.Name] = ch.New.Clone()
			stats.Values++
		}
	}

	return stats
}
