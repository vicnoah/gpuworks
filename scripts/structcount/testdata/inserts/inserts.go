// Package inserts is the fixture of the inserts measure: every form of an
// insert of an entity, in the allowed function or not. Each insert the
// measure must count is marked "counted".
package inserts

import "gorm.io/gorm"

type Deployment struct {
	ID   uint
	Name string
}

type Node struct{ ID uint }

// create is the one function allowed to insert a Deployment.
func create(tx *gorm.DB, d *Deployment) error {
	return tx.Create(d).Error
}

func elsewhere(tx *gorm.DB, d *Deployment) {
	rows := []Deployment{{Name: "a"}}
	tx.Create(d)                                     // counted
	tx.CreateInBatches(&rows, 10)                    // counted
	tx.Save(&Deployment{Name: "b"})                  // counted
	tx.Where("name = ?", "c").FirstOrCreate(d)       // counted
	tx.Model(&Deployment{}).Create(map[string]any{}) // counted
	q := tx.Model(&Deployment{})
	q.Create(map[string]any{"name": "d"})            // counted
	tx.Table("deployments").Create(map[string]any{}) // counted
	tx.Table("deployments AS d").Create(&struct{}{}) // counted
	var row any = d
	tx.Create(row)                                       // an interface row: not attributed
	tx.Table("nodes").Create(map[string]any{})           // another table
	tx.Create(&Node{})                                   // another entity
	tx.Model(&Deployment{}).Where("id = ?", 1).Delete(d) // not an insert
}
