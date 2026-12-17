package store

// TemplateSpecImage is a spec's image and the further pull references it
// declares for it (ADR 0038), as the catalog holds them now. ImageSources is
// the column as stored: JSON []string, blank when none.
type TemplateSpecImage struct {
	Image        string
	ImageSources string
}

// TemplateSpecImages reads the image and image sources of the named specs in
// one query (by template id, then filtered), whatever the number of keys, the
// way TemplateSpecAPIContracts reads their contracts. A key with no spec any
// more is absent from the answer.
func (s *Store) TemplateSpecImages(keys []TemplateSpecKey) (map[TemplateSpecKey]TemplateSpecImage, error) {
	out := make(map[TemplateSpecKey]TemplateSpecImage, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	wanted := make(map[TemplateSpecKey]bool, len(keys))
	ids := make([]uint, 0, len(keys))
	seen := map[uint]bool{}
	for _, key := range keys {
		wanted[key] = true
		if !seen[key.TemplateID] {
			seen[key.TemplateID] = true
			ids = append(ids, key.TemplateID)
		}
	}
	var rows []InferenceSpecRow
	if err := s.reader().Select("model_id", "source", "name", "image", "image_sources").Where("model_id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		key := TemplateSpecKey{TemplateID: row.ModelID, Source: row.Source, Name: row.Name}
		if wanted[key] {
			out[key] = TemplateSpecImage{Image: row.Image, ImageSources: row.ImageSources}
		}
	}
	return out, nil
}
