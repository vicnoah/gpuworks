package store

import (
	"encoding/json"

	"gorm.io/gorm"
)

// backfillInstanceGPUIdents gives instances placed before Instance.GPUIdents
// existed the identity of the cards their device indexes name right now.
// Afterwards only realignInstanceGPUs maintains the binding.
//
// The queries go through the models rather than raw column names: GORM
// spells these fields in ways the hand cannot guess (gpus.pc_ie_bdf,
// instances.gp_uindexes), and a typo here would silently back-fill nothing.
func backfillInstanceGPUIdents(db *gorm.DB) error {
	var cards []GPU
	if err := db.Select("NodeID", "Index", "UUID", "PCIeBDF").Find(&cards).Error; err != nil {
		return err
	}
	cardsOf := map[uint][]GPU{}
	for _, c := range cards {
		cardsOf[c.NodeID] = append(cardsOf[c.NodeID], c)
	}
	byNode := make(map[uint]map[int]string, len(cardsOf))
	for node, nodeCards := range cardsOf {
		byNode[node] = storedCardIdents(nodeCards)
	}
	if len(byNode) == 0 {
		return nil
	}
	var instances []Instance
	if err := db.Select("ID", "NodeID", "GPUIndexes").Where("gp_uindexes <> ''").Find(&instances).Error; err != nil {
		return err
	}
	for _, inst := range instances {
		var indexes []int
		if err := json.Unmarshal([]byte(inst.GPUIndexes), &indexes); err != nil || len(indexes) == 0 {
			continue
		}
		idents := identsForIndexes(indexes, byNode[inst.NodeID])
		if len(idents) == 0 {
			continue
		}
		raw, err := json.Marshal(idents)
		if err != nil {
			continue
		}
		if err := db.Model(&Instance{}).Where("id = ?", inst.ID).Update("GPUIdents", string(raw)).Error; err != nil {
			return err
		}
	}
	return nil
}
