package player

import (
	"github.com/helix-bedrock/helix/world"
	"github.com/helix-bedrock/protocol"
	"github.com/helix-bedrock/world/cube"
)

func (s *Host) NewReadOnlyDoubleChestMenu(title string) *Menu {
	m := s.NewMenu(MenuDoubleChest, title)
	m.readOnly = true
	return m
}

func (p *Player) readOnlyMenuReady() bool {
	w := &p.window
	if !w.open || w.menu == nil || w.menu.Viewer() != p || w.inv != w.menu.inv || p.entity == nil ||
		p.dead() || p.moving != nil || !p.abilities.Flag(AbilityOpenContainers) {
		return false
	}
	r := p.entity.Region()
	return r != nil && r.Dimension() == w.dim &&
		p.readOnlyStandReady(r, w.menu.at[0]) && p.readOnlyStandReady(r, w.menu.at[1])
}

func (p *Player) readOnlyMenuSpot(r *world.Region) ([2]cube.Pos, bool) {
	feet := p.BlockPos()
	for _, y := range [...]int{2, 3, -2} {
		for _, dx := range [...]int{0, -1} {
			a := feet.Add(cube.Pos{dx, y, 0})
			b := a.Side(cube.FaceEast)
			if a[0]>>4 == b[0]>>4 && p.readOnlyStandReady(r, a) && p.readOnlyStandReady(r, b) {
				return [2]cube.Pos{a, b}, true
			}
		}
	}
	return [2]cube.Pos{}, false
}

func (p *Player) readOnlyStandReady(r *world.Region, pos cube.Pos) bool {
	if r == nil || !p.nearEnderStand(pos) {
		return false
	}
	h := r.Dimension().Range()
	if pos[1] < h[0] || pos[1] > h[1] {
		return false
	}
	for layer := range uint8(2) {
		if block, ok := r.Block(pos, layer); !ok || block != p.s.reg.Blocks.Air() {
			return false
		}
	}
	if _, ok := r.BlockEntity(pos); ok {
		return false
	}
	chunk := world.ChunkPos(int32(pos[0]), int32(pos[2]))
	sent, _, _ := r.ViewerChunkZone(p.viewer, chunk)
	return sent
}

func (p *Player) activateReadOnlyMenu(m *Menu, req protocol.ItemStackRequest) {
	if !m.readOnlyShown || !p.readOnlyMenuReady() {
		return
	}
	slot, item, ok := readOnlySelection(m.inv, p.inventory.ui[cursorSlot], req)
	if !ok {
		return
	}
	p.requests.work = p.inventory
	e := ContainerItemEvent{
		Player: p, Region: p.entity.Region(), Kind: m.inv.Kind(), Inventory: m.inv, Menu: m,
		Slot: slot, Change: ItemRemoved, Old: item, Cursor: item,
	}
	p.s.game.containerItemEv.fire(&e)
}

func readOnlySelection(inv *Inventory, cursor ItemStack, req protocol.ItemStackRequest) (int, ItemStack, bool) {
	if len(req.Actions) != 1 || !cursor.Empty() {
		return 0, ItemStack{}, false
	}
	take, ok := req.Actions[0].(*protocol.TakeStackRequestAction)
	if !ok || take == nil || take.Source.Container.ContainerID != containerLevelEntity ||
		take.Destination.Container.ContainerID != containerCursor || take.Destination.Slot != cursorSlot ||
		take.Destination.StackNetworkID != 0 {
		return 0, ItemStack{}, false
	}
	slot := int(take.Source.Slot)
	item := inv.Item(slot)
	if item.Empty() || item.NetID <= 0 || take.Source.StackNetworkID != item.NetID || take.Count != item.Count {
		return 0, ItemStack{}, false
	}
	return slot, item, true
}

func (m *Menu) SetDisplayItem(slot int, name string) bool {
	if m == nil || !m.readOnly {
		return false
	}
	at := m.inv.At(slot)
	id, ok := m.s.reg.Items.DisplayID(name)
	if !ok || at == nil {
		return false
	}
	placeholder, ok := m.s.NewItem(displayPlaceholder, 1, 0)
	if !ok {
		return false
	}
	if m.displayItems == nil {
		m.displayItems = make(map[int]int16)
	}
	m.displayItems[slot] = id
	*at = m.s.freshStack(placeholder)
	m.inv.RefreshSlots(slot)
	return true
}

func (h menuHolder) DisplayItem(p *Player, slot int) (protocol.ItemInstance, bool) {
	inv := h.m.inv
	if !h.m.readOnly || p == nil || h.m.Viewer() != p || p.s != h.m.s {
		return protocol.ItemInstance{}, false
	}
	id := h.m.displayItems[slot]
	stack := inv.Item(slot)
	if id == 0 || stack.Name != displayPlaceholder || stack.Count != 1 || stack.NetID <= 0 {
		return protocol.ItemInstance{}, false
	}
	return protocol.ItemInstance{
		StackNetworkID: stack.NetID,
		Stack:          protocol.ItemStack{ItemType: protocol.ItemType{NetworkID: int32(id)}, Count: 1},
	}, true
}

func (m *Menu) ReplaceReadOnlyDisplayFrom(staged *Menu) bool {
	if m == nil || staged == nil || m == staged || !m.readOnly || !staged.readOnly ||
		m.s == nil || m.s != staged.s || m.kind != staged.kind || m.inv == nil || staged.inv == nil ||
		staged.Viewer() != nil || m.inv.Size() != staged.inv.Size() {
		return false
	}
	items := make([]ItemStack, m.inv.Size())
	display := make(map[int]int16, len(staged.displayItems))
	for slot, id := range staged.displayItems {
		if slot < 0 || slot >= len(items) || id == 0 {
			return false
		}
		item := staged.inv.Item(slot)
		if item.Name != displayPlaceholder || item.Count != 1 || item.NetID <= 0 {
			return false
		}
		display[slot] = id
	}
	for slot := range items {
		if m.inv.At(slot) == nil {
			return false
		}
		items[slot] = m.s.freshStack(staged.inv.Item(slot))
	}
	for slot, item := range items {
		*m.inv.At(slot) = item
	}
	m.displayItems = display
	m.inv.Refresh()
	return true
}

const displayPlaceholder = "minecraft:paper"
