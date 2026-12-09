package store

import (
	"encoding/json"
	"errors"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/imagecatalog/pullref"
)

// ImageOmniSupport resolves official catalog evidence for deployment evaluation.
func (s *Store) ImageOmniSupport(ref string) *bool {
	row, err := s.ResolveImageRef(ref)
	if err == nil {
		if row.Source == "official" {
			return row.VLLMOmni
		}
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil
	}

	key, digest, pinned := strings.Cut(pullref.RefKey(ref), "@")
	if !pinned || key == "" || digest == "" {
		return nil
	}
	repository := omniRepository(key)
	var rows []Image
	if err := s.reader().Where("source = ? AND registry_digest = ?", "official", digest).Order("id ASC").Find(&rows).Error; err != nil {
		return nil
	}
	for _, row := range rows {
		if omniRepository(row.ImageRef) == repository {
			return row.VLLMOmni
		}
	}
	for _, row := range rows {
		var sources []string
		if json.Unmarshal([]byte(row.RegistrySources), &sources) != nil {
			continue
		}
		for _, source := range sources {
			if !pullref.IsArchiveURL(source) && omniRepository(source) == repository {
				return row.VLLMOmni
			}
		}
	}
	return nil
}

func omniRepository(ref string) string {
	name, _, _ := strings.Cut(pullref.RefKey(ref), "@")
	if colon := strings.LastIndex(name, ":"); colon > strings.LastIndex(name, "/") {
		return name[:colon]
	}
	return name
}
