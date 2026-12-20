package model

import (
	"errors"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// The durable status is authoritative. This additional gate closes the brief
// stale-cache window while an operator moves an existing channel into quarantine.
var quarantineChannelGate sync.Map

func SetChannelQuarantined(id int, blocked bool) {
	if id <= 0 {
		return
	}
	if blocked {
		quarantineChannelGate.Store(id, true)
	} else {
		quarantineChannelGate.Delete(id)
	}
}
func IsChannelQuarantined(id int) bool { _, ok := quarantineChannelGate.Load(id); return ok }
func LoadQuarantineChannelGates() error {
	var ids []int
	if err := DB.Model(&Channel{}).Where("status = ?", common.ChannelStatusQuarantined).Pluck("id", &ids).Error; err != nil {
		return err
	}
	for _, id := range ids {
		SetChannelQuarantined(id, true)
	}
	return nil
}

// DeleteQuarantinedChannel follows the channel/ability deletion lifecycle in a
// single transaction, with an additional durable quarantine ownership check.
// It must never delete a channel already returned to the formal pool.
func DeleteQuarantinedChannel(id int, marker string) error {
	if id <= 0 || marker == "" {
		return errors.New("invalid quarantine source")
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var channel Channel
		err := lockForUpdate(tx).First(&channel, id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return tx.Where("channel_id = ?", id).Delete(&Ability{}).Error
		}
		if err != nil {
			return err
		}
		pending, _ := channel.GetOtherInfo()["quarantine_pending_marker"].(string)
		if channel.Status != common.ChannelStatusQuarantined || pending != marker {
			return errors.New("quarantine source is no longer isolated")
		}
		deleted := tx.Where("id = ? AND status = ? AND other_info = ?", id, common.ChannelStatusQuarantined, channel.OtherInfo).Delete(&Channel{})
		if deleted.Error != nil {
			return deleted.Error
		}
		if deleted.RowsAffected != 1 {
			return errors.New("quarantine source changed during deletion")
		}
		return tx.Where("channel_id = ?", id).Delete(&Ability{}).Error
	})
}
