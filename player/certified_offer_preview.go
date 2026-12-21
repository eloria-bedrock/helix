package player

import (
	"github.com/helix-bedrock/protocol/nbt"
	"github.com/helix-bedrock/world/hx"
	"github.com/helix-bedrock/world/nbtkey"
)

func (o TradeOffer) PreviewItem() (ItemStack, bool) {
	if o.player == nil || o.id == 0 || len(o.record) == 0 || len(o.record) > 32<<10 {
		return ItemStack{}, false
	}
	var m map[string]any
	if err := nbt.UnmarshalEncoding(o.record, &m, nbt.LittleEndian); err != nil {
		return ItemStack{}, false
	}
	for k, value := range m {
		switch k {
		case nbtkey.Name, nbtkey.Count, nbtkey.Damage, nbtkey.Tag:
		case nbtkey.WasPickedUp:
			if value != uint8(0) {
				return ItemStack{}, false
			}
		default:
			return ItemStack{}, false
		}
	}
	if _, ok := m[nbtkey.Damage].(int16); !ok {
		return ItemStack{}, false
	}
	tag, ok := m[nbtkey.Tag].(map[string]any)
	if _, exists := m[nbtkey.Tag]; exists && !ok {
		return ItemStack{}, false
	}
	if tag[nbtkey.Items] != nil || tag[nbtkey.StorageContent] != nil || tag[nbtkey.BundleID] != nil ||
		tag[hx.ItemsRefTag] != nil || tag[hx.PagesRefTag] != nil {
		return ItemStack{}, false
	}
	item := itemFromNBT(m)
	if item.Empty() || len(item.stored) != 0 || !tradeStackStable(item) {
		return ItemStack{}, false
	}
	return item, true
}
