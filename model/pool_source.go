package model

import "gorm.io/gorm"

// PoolSourceChannels returns just enough local state to match one source group.
// Only a transaction performing a confirmed merge reads the existing raw key.
func PoolSourceChannels(db *gorm.DB, ids []int, lock bool) ([]Channel, error) {
	var rows []Channel
	q := db.Where("id IN ?", ids)
	if lock {
		q = lockForUpdate(q)
	} else {
		q = q.Omit("key")
	}
	err := q.Order("id ASC").Find(&rows).Error
	return rows, err
}

func AddPoolSourceGroup(tx *gorm.DB, ch Channel, group string) error {
	current := ch.Group + "," + group
	if err := tx.Model(&Channel{}).Where("id = ?", ch.Id).Update("group", current).Error; err != nil {
		return err
	}
	ch.Group = group
	return ch.AddAbilities(tx)
}
