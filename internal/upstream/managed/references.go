package managed

import (
	"path"
	"sort"
	"strings"
)

// FindReferencesIn reports the files of a given set that proxy to the managed
// upstream name. files maps a file path, as reported by an agent node, to its
// content.
//
// The function is pure: it never reads the filesystem, so the controller can
// scan the configuration files of a standalone agent node. The reference type is
// derived from the parent directory: files under sites-available are sites and
// every other file is a configuration file. The managed upstream's own file
// (conf.d/upstream-<name>.conf) is skipped, mirroring FindReferences, which
// excludes the upstream file it is asking about.
//
// The result is sorted by path so the UI and tests see a stable order.
func FindReferencesIn(files map[string]string, name string) []Reference {
	pattern := referencePattern(name)
	selfName := filePrefix + name + fileSuffix

	refs := make([]Reference, 0, len(files))
	for filePath, content := range files {
		base := path.Base(filePath)
		if base == selfName {
			continue
		}
		if !pattern.MatchString(content) {
			continue
		}
		refType := ReferenceConfig
		if path.Base(path.Dir(filePath)) == "sites-available" {
			refType = ReferenceSite
		}
		refs = append(refs, Reference{Type: refType, Name: base, Path: filePath})
	}

	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Path != refs[j].Path {
			return refs[i].Path < refs[j].Path
		}
		return strings.Compare(refs[i].Type, refs[j].Type) < 0
	})
	return refs
}
