package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// The runner catalog generator identifies releases with a date and eight hex digits.
var publishedCatalogVersion = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}\.[0-9a-f]{8}$`)

// IsLegacyProjection identifies a lossy catalog emitted for older readers: a
// schema 3 projection, or a schema 4 projection of a schema 5 catalog. A
// server that reads the full catalog must not apply one in its place, which
// would drop what the projection leaves out.
func (m Manifest) IsLegacyProjection() bool {
	switch m.SchemaVersion {
	case 3, SelectionSchema:
	default:
		return false
	}
	marker := fmt.Sprintf("schema%d", m.SchemaVersion)
	if version, ok := strings.CutSuffix(m.CatalogVersion, "-"+marker); ok {
		return publishedCatalogVersion.MatchString(version)
	}
	// A projection of a catalog with a custom version is <marker>.<SHA-256>.
	suffix, ok := strings.CutPrefix(m.CatalogVersion, marker+".")
	if !ok || len(suffix) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(suffix)
	return err == nil
}

// SelectionCatalog is the schema 4 projection of a schema 5 catalog, for
// servers that read schema 4 (up to v26.12.0): the KV offload declarations
// are dropped, everything else is kept. A catalog of schema 4 or older is
// returned unchanged.
func SelectionCatalog(body []byte) ([]byte, error) {
	m, err := Parse(body)
	if err != nil || m.SchemaVersion <= SelectionSchema {
		return body, err
	}
	m.SchemaVersion = SelectionSchema
	for _, series := range m.Series {
		for i := range series.Versions {
			series.Versions[i].KVOffload = nil
		}
	}
	return projected(m)
}

// LegacyCatalog is the schema 3 projection of a schema 4 or 5 catalog. A
// schema 3 reader selects a partially eligible multi-platform image as multi.
// Only manual releases need to be hidden from its automatic selector.
// Its deprecated rows still resolve explicit references and their mirrors.
func LegacyCatalog(body []byte) ([]byte, error) {
	m, err := Parse(body)
	if err != nil || m.SchemaVersion < SelectionSchema {
		return body, err
	}
	m.SchemaVersion = 3
	for _, series := range m.Series {
		for i := range series.Versions {
			v := &series.Versions[i]
			if v.AutoSelect == "manual" && !v.Deprecated {
				v.Deprecated = true
				v.DeprecatedSince = m.CatalogVersion
			}
			v.AutoSelect = ""
			v.RegistryDigest = ""
			v.KVOffload = nil
		}
	}
	return projected(m)
}

// projected marks m, already rewritten to an older schema, as that schema's
// projection and seals it.
func projected(m Manifest) ([]byte, error) {
	m.Signature = ""
	marker := fmt.Sprintf("schema%d", m.SchemaVersion)
	if publishedCatalogVersion.MatchString(m.CatalogVersion) {
		m.CatalogVersion += "-" + marker
	} else {
		// A custom source version must still produce a recognizable projection.
		m.SHA256 = ""
		m.CatalogVersion = marker + "." + ComputeSHA256(m)
	}
	m.SHA256 = ComputeSHA256(m)
	body, err := json.MarshalIndent(m, "", "  ")
	return append(body, '\n'), err
}
