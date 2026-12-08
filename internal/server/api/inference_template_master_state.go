package api

import (
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/deployment"
	"gpuworks.ai/gpuworks/internal/server/inferencecatalog"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// inferenceTemplatePage is one page of GET /inference-templates with each
// row's master state, and the states by template id for the ETag.
func (a *apiHandlers) inferenceTemplatePage(filtered []store.InferenceModel, query listQuery) (dto.InferenceTemplatePage, map[uint]string, error) {
	var states map[uint]string
	var err error
	page := pageOf(filtered, query, func(page []store.InferenceModel) []dto.InferenceTemplate {
		if states, err = a.templateMasterStates(page); err != nil {
			return nil
		}
		items := make([]dto.InferenceTemplate, 0, len(page))
		for _, model := range page {
			view := inferenceTemplateView(model)
			view.MasterState = states[model.ID]
			items = append(items, view)
		}
		return items
	})
	return page, states, err
}

// templateMasterStates answers dto.InferenceTemplate.MasterState for a page
// of templates. A template's registered models are the ones the deploy form
// offers for any of its specs' weight sources (offeredWeightModels, as GET
// /inference-templates/weight-models lists them); they are in place when one has its own files ready
// (modelFilesReady, the summary those choices show). The reads are batched
// for the whole page: one lookup of the models by repository id through its
// index, then the presence facts of the matched models only
// (store.ModelPresenceFacts), whatever the number of templates.
func (a *apiHandlers) templateMasterStates(models []store.InferenceModel) (map[uint]string, error) {
	sources := make(map[uint][]inferencecatalog.WeightSource, len(models))
	var all []inferencecatalog.WeightSource
	for _, model := range models {
		for i := range model.Specs {
			sources[model.ID] = append(sources[model.ID], deployment.SpecWeightSources(&model.Specs[i])...)
		}
		all = append(all, sources[model.ID]...)
	}
	candidates, err := a.d.Store.ModelArtifactsBySourceIDs(deployment.WeightSourceRepoIDs(all)...)
	if err != nil {
		return nil, err
	}
	offered := make(map[uint][]uint, len(models))
	ids, seenModel := []uint{}, map[uint]bool{}
	for _, model := range models {
		for _, source := range sources[model.ID] {
			for _, candidate := range offeredWeightModels(source, candidates) {
				offered[model.ID] = append(offered[model.ID], candidate.ID)
				if !seenModel[candidate.ID] {
					seenModel[candidate.ID] = true
					ids = append(ids, candidate.ID)
				}
			}
		}
	}
	ready := map[uint]bool{}
	registered := map[uint]bool{}
	if len(ids) > 0 {
		files, storages, nodes, err := a.d.Store.ModelPresenceFacts(ids)
		if err != nil {
			return nil, err
		}
		lookup := presenceLookup{PreparationReads: deployment.NewPreparationReads(a.d.Preparation), files: files, storages: storages, nodes: nodes}
		for id := range files {
			var row dto.Model
			lookup.fill(&row, id)
			registered[id] = true // a model deleted since the lookup has no entry
			ready[id] = modelFilesReady(modelPresenceSummary(row))
		}
	}
	states := make(map[uint]string, len(models))
	for _, model := range models {
		state := dto.TemplateMasterUnregistered
		for _, id := range offered[model.ID] {
			if ready[id] {
				state = dto.TemplateMasterPresent
				break
			}
			if registered[id] {
				state = dto.TemplateMasterAbsent
			}
		}
		states[model.ID] = state
	}
	return states, nil
}
