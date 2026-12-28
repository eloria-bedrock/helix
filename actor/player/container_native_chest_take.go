package player

import (
	"bytes"
	"maps"
	"reflect"

	"github.com/helix-bedrock/helix/world"
	"github.com/helix-bedrock/protocol"
	"github.com/helix-bedrock/protocol/nbt"
	"github.com/helix-bedrock/world/mcdb"
	"github.com/helix-bedrock/world/nbtkey"
)

const nativeTakeItemLimit = 8 << 10

type nativeChestTake struct {
	binding          mcdb.PlayerCheckpointBinding
	region           *world.Region
	entity           *world.Entity
	source, pair     *Chest
	windowID         byte
	sourceInventory  *Inventory
	sourceWindowSlot int
	inventoryNetID   int32
}

func (p *Player) nativeChestTakeBefore(req protocol.ItemStackRequest) *nativeChestTake {
	if !p.EnableCertifiedTrade() || p.entity == nil || p.moving != nil || p.dead() || len(req.Actions) != 1 {
		return nil
	}

	from, dst, _, ok := nativeChestMove(req)
	if !ok || from.Container.ContainerID != containerLevelEntity {
		return nil
	}
	switch dst.Container.ContainerID {
	case containerHotbar, containerInventory, containerCombined:
	default:
		return nil
	}
	r, w := p.entity.Region(), &p.window
	if r == nil || r.Dimension() != w.dim || !w.open || w.kind != ContainerChest ||
		w.menu != nil || w.cart != nil || w.boat != nil || w.horse != nil || w.inv == nil {
		return nil
	}
	at, into := int(from.Slot), int(dst.Slot)
	if into >= inventorySize || (dst.Container.ContainerID == containerHotbar && into >= hotbarSize) ||
		(dst.Container.ContainerID == containerInventory && into < hotbarSize) {
		return nil
	}
	source, pair, halfSlot, ok := nativeChestHalf(w.inv, at)
	if !ok || !p.hasNativeChestAt(r, source) || (pair != nil && !p.hasNativeChestAt(r, pair)) {
		return nil
	}
	open := p.windowChest(r)
	if open == nil || (open != source && open != pair) {
		return nil
	}
	if pair != nil && (!source.paired || !pair.paired || source.partner != pair.pos ||
		pair.partner != source.pos || source.lead == pair.lead) {
		return nil
	}
	beforeSource, ok := freezeNativeTakeItem(w.inv.Item(at))
	if !ok || beforeSource.Empty {
		return nil
	}
	beforeInventory, ok := freezeNativeTakeItem(p.inventory.main[into])
	if !ok || !beforeInventory.Empty {
		return nil
	}
	b := mcdb.PlayerCheckpointBinding{
		Player: p.ids, Dimension: r.Dimension().ID(), Chunk: world.ChunkPos(int32(source.pos[0]), int32(source.pos[2])),
		Block: nativeChestBlock(source), SourceLead: pair != nil && source.lead, SourceSlot: uint8(halfSlot), InventorySlot: uint8(into),
		SourceBefore: beforeSource, InventoryBefore: beforeInventory,
	}
	if pair != nil {
		other := nativeChestBlock(pair)
		b.PairBlock = &other
	}
	return &nativeChestTake{
		binding: b, region: r, entity: p.entity, source: source, pair: pair, windowID: w.id,
		sourceInventory: w.inv, sourceWindowSlot: at,
	}
}

func (p *Player) nativeChestTakeAccepted(req protocol.ItemStackRequest, touched []slotRef, take *nativeChestTake) bool {
	if take == nil || !p.nativeTakeWindowCurrent(take) || len(touched) != 2 || p.requests.refresh ||
		len(p.requests.storage) != 0 || len(p.requests.drops) != 0 || !p.nativeTakeOutsideSlotsUnchanged(take) {
		return false
	}
	st, source, dest := &p.requests.work, take.sourceWindowSlot, int(take.binding.InventorySlot)
	if len(st.open) != take.sourceInventory.Size() || source >= len(st.open) ||
		touched[0].kind != containerLevelEntity || touched[0].dynamic != 0 || touched[0].stack != &st.open[source] ||
		touched[1].kind != containerCombined || touched[1].dynamic != 0 || touched[1].stack != &st.main[dest] ||
		!nativeTakeItemMatches(take.sourceInventory.Item(source), take.binding.SourceBefore) ||
		!nativeTakeItemMatches(p.inventory.main[dest], take.binding.InventoryBefore) {
		return false
	}
	b := &take.binding
	var ok bool
	b.SourceAfter, ok = freezeNativeTakeItem(st.open[source])
	if !ok {
		return false
	}
	b.InventoryAfter, ok = freezeNativeTakeItem(st.main[dest])
	if !ok || st.main[dest].NetID <= 0 {
		return false
	}
	_, _, amount, accepted := nativeChestMove(req)
	if !accepted || !b.SourceAfter.Empty || !conservedNativeTake(*b, amount) {
		return false
	}
	take.inventoryNetID = st.main[dest].NetID
	return true
}

func (p *Player) publishNativeChestTake(take *nativeChestTake) {
	if p.nativeTakeWindowCurrent(take) && nativeTakeItemMatches(take.sourceInventory.Item(take.sourceWindowSlot), take.binding.SourceAfter) &&
		p.inventory.main[take.binding.InventorySlot].NetID == take.inventoryNetID &&
		nativeTakeItemMatches(p.inventory.main[take.binding.InventorySlot], take.binding.InventoryAfter) {
		p.requests.acceptedChestTake = take
		if g := p.saveLanes(); g != nil {
			p.saveCertifiedChestTake(g, take.region)
		}
	}
}

func (p *Player) nativeTakeWindowCurrent(take *nativeChestTake) bool {
	if take == nil || p.entity == nil || p.entity != take.entity || p.entity.Region() != take.region ||
		p.moving != nil || p.dead() || !p.window.open || p.window.kind != ContainerChest || p.window.menu != nil ||
		p.window.cart != nil || p.window.boat != nil || p.window.horse != nil || p.window.dim != take.region.Dimension() ||
		p.window.id != take.windowID || p.window.inv != take.sourceInventory || p.ids != take.binding.Player {
		return false
	}
	src, pair, slot, ok := nativeChestHalf(p.window.inv, take.sourceWindowSlot)
	return ok && src == take.source && pair == take.pair && slot == int(take.binding.SourceSlot) &&
		p.hasNativeChestAt(take.region, src) && (pair == nil || p.hasNativeChestAt(take.region, pair) &&
		src.paired && pair.paired && src.partner == pair.pos && pair.partner == src.pos && src.lead == take.binding.SourceLead && pair.lead != src.lead)
}

func (p *Player) hasNativeChestAt(r *world.Region, c *Chest) bool {
	if c == nil || c.s != p.s || c.ender || c.cart != nil || c.boat != nil || c.shulker ||
		c.machine != nil || c.furnace != nil || c.brewing != nil || c.pending || c.cold || c.warming ||
		c.saved[nbtkey.LootTable] != nil {
		return false
	}
	return p.s.chestAt(r, c.pos) == c
}

func nativeChestHalf(inv *Inventory, slot int) (source, other *Chest, halfSlot int, ok bool) {
	if inv == nil || inv.Kind() != ContainerChest || slot < 0 || slot >= inv.Size() {
		return nil, nil, 0, false
	}
	switch h := inv.Holder().(type) {
	case chestHolder:
		if h.Chest != nil && !h.paired && inv.Size() == chestSize && slot < chestSize {
			return h.Chest, nil, slot, true
		}
	case doubleHolder:
		if h.lead != nil && h.follower != nil && h.lead != h.follower && inv.Size() == 2*chestSize {
			if slot < chestSize {
				return h.lead, h.follower, slot, true
			}
			return h.follower, h.lead, slot - chestSize, true
		}
	}
	return nil, nil, 0, false
}

func nativeChestBlock(c *Chest) [3]int32 {
	return [3]int32{int32(c.pos[0]), int32(c.pos[1]), int32(c.pos[2])}
}

func (p *Player) nativeTakeOutsideSlotsUnchanged(take *nativeChestTake) bool {
	a, b := &p.inventory, &p.requests.work
	if len(b.open) != take.sourceInventory.Size() || a.held != b.held {
		return false
	}
	for i := range a.main {
		if i != int(take.binding.InventorySlot) && !ItemStack.Unchanged(a.main[i], b.main[i]) {
			return false
		}
	}
	for i := range b.open {
		if i != take.sourceWindowSlot && !ItemStack.Unchanged(take.sourceInventory.Item(i), b.open[i]) {
			return false
		}
	}
	for _, group := range [][2][]ItemStack{{a.armor[:], b.armor[:]}, {a.offhand[:], b.offhand[:]}, {a.ui[:], b.ui[:]}, {a.ender[:], b.ender[:]}} {
		for i := range group[0] {
			if !ItemStack.Unchanged(group[0][i], group[1][i]) {
				return false
			}
		}
	}
	return true
}

func freezeNativeTakeItem(s ItemStack) (mcdb.CheckpointSlotItem, bool) {
	if s.Empty() {
		return mcdb.CheckpointSlotItem{Empty: true}, true
	}
	if !tradeStackStable(s) || s.StorageID != 0 {
		return mcdb.CheckpointSlotItem{}, false
	}
	record, err := nbt.MarshalEncoding(s.NBT(0, false), nbt.LittleEndian)
	if err != nil || len(record) == 0 || len(record) > nativeTakeItemLimit {
		return mcdb.CheckpointSlotItem{}, false
	}
	var data map[string]any
	if err = nbt.UnmarshalEncoding(record, &data, nbt.LittleEndian); err != nil {
		return mcdb.CheckpointSlotItem{}, false
	}
	delete(data, nbtkey.Slot)
	return mcdb.CheckpointSlotItem{Data: data}, true
}

func nativeTakeItemMatches(s ItemStack, expected mcdb.CheckpointSlotItem) bool {
	got, ok := freezeNativeTakeItem(s)
	if !ok || got.Empty != expected.Empty {
		return false
	}
	if got.Empty {
		return len(expected.Data) == 0
	}
	a, errA := nbt.MarshalEncoding(got.Data, nbt.LittleEndian)
	b, errB := nbt.MarshalEncoding(expected.Data, nbt.LittleEndian)
	return errA == nil && errB == nil && bytes.Equal(a, b)
}

func conservedNativeTake(b mcdb.PlayerCheckpointBinding, amount uint8) bool {
	if amount == 0 || b.SourceBefore.Empty || b.InventoryAfter.Empty {
		return false
	}
	identity := maps.Clone(b.SourceBefore.Data)
	if name, _ := identity[nbtkey.Name].(string); name == "" {
		return false
	}
	delete(identity, nbtkey.Count)
	var counts [4]int
	for i, item := range [4]mcdb.CheckpointSlotItem{b.SourceBefore, b.SourceAfter, b.InventoryBefore, b.InventoryAfter} {
		if item.Empty {
			if len(item.Data) != 0 {
				return false
			}
			continue
		}
		count, ok := item.Data[nbtkey.Count].(uint8)
		if !ok || count == 0 {
			return false
		}
		current := maps.Clone(item.Data)
		delete(current, nbtkey.Count)
		if !reflect.DeepEqual(identity, current) {
			return false
		}
		counts[i] = int(count)
	}
	return counts[0]-counts[1] == int(amount) && counts[3]-counts[2] == int(amount)
}
func nativeChestMove(req protocol.ItemStackRequest) (source, destination protocol.StackRequestSlotInfo, count uint8, ok bool) {
	if len(req.Actions) != 1 {
		return
	}
	switch move := req.Actions[0].(type) {
	case *protocol.TakeStackRequestAction:
		if move != nil {
			return move.Source, move.Destination, move.Count, move.Count != 0
		}
	case *protocol.PlaceStackRequestAction:
		if move != nil {
			return move.Source, move.Destination, move.Count, move.Count != 0
		}
	}
	return
}
