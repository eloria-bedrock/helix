package player

import (
	"bytes"
	"errors"

	"github.com/helix-bedrock/protocol/nbt"
	"github.com/helix-bedrock/world/nbtkey"
)

var errCheckpointSlot = errors.New("durable slot does not match the reserved offer")

func applyDurableTradeSlot(data map[string]any, slot int, before, after []byte) (map[string]any, error) {
	if slot < 0 || slot >= inventorySize || len(before) == 0 || len(after) == 0 {
		return nil, errCheckpointSlot
	}
	raw, err := nbt.MarshalEncoding(data, nbt.LittleEndian)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err = nbt.UnmarshalEncoding(raw, &out, nbt.LittleEndian); err != nil {
		return nil, err
	}
	list, ok := out["Inventory"].([]any)
	if !ok {
		return nil, errCheckpointSlot
	}
	match := -1
	for i, entry := range list {
		m, ok := entry.(map[string]any)
		if !ok {
			return nil, errCheckpointSlot
		}
		k, ok := m[nbtkey.Slot].(uint8)
		if !ok || int(k) != slot {
			continue
		}
		if match >= 0 {
			return nil, errCheckpointSlot
		}
		delete(m, nbtkey.Slot)
		old, err := nbt.MarshalEncoding(m, nbt.LittleEndian)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(old, before) {
			return nil, errCheckpointSlot
		}
		match = i
	}
	if match < 0 {
		return nil, errCheckpointSlot
	}
	var replacement map[string]any
	if err = nbt.UnmarshalEncoding(after, &replacement, nbt.LittleEndian); err != nil {
		return nil, err
	}
	if len(replacement) == 0 {
		return nil, errCheckpointSlot
	}
	if _, ok := replacement[nbtkey.Slot]; ok {
		return nil, errCheckpointSlot
	}
	n, ok := replacement[nbtkey.Count].(uint8)
	if !ok || n == 0 {
		return nil, errCheckpointSlot
	}
	if held, ok := out["SelectedInventorySlot"].(int32); ok && int(held) == slot {
		var hand map[string]any
		if err = nbt.UnmarshalEncoding(after, &hand, nbt.LittleEndian); err != nil {
			return nil, err
		}
		out[nbtkey.Mainhand] = []any{hand}
	}
	replacement[nbtkey.Slot] = uint8(slot)
	list[match] = replacement
	return out, nil
}
