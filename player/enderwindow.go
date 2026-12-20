package player

import (
	"github.com/helix-bedrock/helix-data/blockname"
	"github.com/helix-bedrock/helix-data/statename"
	"github.com/helix-bedrock/helix/world"
	"github.com/helix-bedrock/protocol/packet"
	"github.com/helix-bedrock/world/cube"
)

const (
	enderStandTicks  = 2
	enderOpenRetries = 3
)

// OpenEnderChest opens the player's own ender chest without placing a block.
// It returns false if the window cannot be opened. Runs: the player's region.
func (p *Player) OpenEnderChest() bool { return p.OpenEnderChestChecked(nil) }

// OpenEnderChestChecked is OpenEnderChest with an optional read-only gate.
// The gate is asked before sending the stand-in and every tick until the window opens.
// Runs: the player's region.
func (p *Player) OpenEnderChestChecked(allow func(*Player) bool) bool {
	if p.entity == nil || p.entity.Region() == nil || p.moving != nil || p.window.open || p.dead() || !p.abilities.Flag(AbilityOpenContainers) {
		return false
	}
	if allow != nil && !allow(p) {
		return false
	}
	r := p.entity.Region()
	feet := p.BlockPos()
	height := r.Dimension().Range()
	pos := feet.Add(cube.Pos{0, -2, 0})
	if pos[1] < height[0] {
		pos[1] = feet[1] + 2
	}
	if feet[1] < height[0] || pos[1] > height[1] || !p.enderStandReady(r, pos) {
		return false
	}
	blocks := p.s.reg.Blocks
	id, ok := blocks.StateID(blockname.EnderChest, map[string]any{statename.CardinalDirection: "north"})
	if !ok {
		return false
	}
	p.restoreEnderStand(r)
	m := &Menu{s: p.s, kind: menuEnderChest, inv: p.EnderChest(), enderAllowed: allow}
	m.viewer.Store(p)
	m.at[0] = pos
	w := &p.window
	p.openWindowState(r, &windowOpening{kind: ContainerEnderChest, window: m.kind.window(), pos: pos, inv: m.inv})
	w.menu, w.menuOpenIn = m, enderStandTicks+1
	p.send(&packet.UpdateBlock{Position: blockPos(pos), NewBlockRuntimeID: blocks.Hash(id), Flags: packet.BlockUpdateNetwork},
		&packet.BlockActorData{Position: blockPos(pos), NBTData: (&Chest{ender: true}).NetworkData(pos)})
	p.flush()
	return true
}

// CloseVirtualEnderChest closes only the window opened by OpenEnderChest.
// A physical ender chest or any other window stays open. Runs: the player's region.
func (p *Player) CloseVirtualEnderChest() {
	if m := p.window.menu; m != nil && m.kind == menuEnderChest {
		p.CloseWindow()
	}
}

// tickEnderStand runs before commands, so the opening tick does not count.
func (p *Player) tickEnderStand() {
	w := &p.window
	if w.restore != nil {
		p.restoreEnderStand(p.entity.Region())
		p.flush()
	}
	if w.menuOpenIn > 1 && w.pendingEnderMenu() {
		w.menuOpenIn--
	}
}

func (p *Player) restoreEnderStand(r *world.Region) {
	w := &p.window
	if m := w.restore; m != nil {
		w.restore = nil
		if r != nil && r.Dimension() == w.dim {
			p.leaveMenu(r, m)
		}
	}
}

func (p *Player) tickEnderWindow() {
	w := &p.window
	if !p.nearEnderStand(w.pos) || p.dead() || p.moving != nil || !p.abilities.Flag(AbilityOpenContainers) {
		p.CloseVirtualEnderChest()
		return
	}
	if w.menuOpenIn == 0 {
		return
	}
	if allow := w.menu.enderAllowed; allow != nil && !allow(p) {
		p.CloseVirtualEnderChest()
		return
	}
	if w.menuOpenIn > 1 {
		return
	}
	if !p.enderStandReady(p.entity.Region(), w.pos) {
		p.CloseVirtualEnderChest()
		return
	}
	w.openTicks, w.menuOpenIn = 0, 0
	p.send(&packet.ContainerOpen{WindowID: w.id, ContainerType: w.window, ContainerPosition: blockPos(w.pos), ContainerEntityUniqueID: -1})
	w.inv.sendAll(p, false)
	p.send(&packet.BlockEvent{Position: blockPos(w.pos), EventType: packet.BlockEventChangeChestState, EventData: 1})
	p.flush()
}

// A busy client may reject ContainerOpen with a close for no window before
// the chat screen has gone away. A named close always ends the window.
func (p *Player) enderClose(pk *packet.ContainerClose) bool {
	w := &p.window
	m := w.menu
	if w.pendingEnderMenu() {
		return m.enderRetries == 0 || pk.WindowID != w.id
	}
	if !pk.ServerSide && pk.WindowID == 0xff && pk.ContainerType == containerTypeNone &&
		w.openTicks < takeOpenTicks && m.enderRetries < enderOpenRetries {
		m.enderRetries++
		w.menuOpenIn = 1 + enderStandTicks*m.enderRetries
		return true
	}
	p.send(&packet.BlockEvent{Position: blockPos(w.pos), EventType: packet.BlockEventChangeChestState})
	w.restore = m
	return false
}

func (p *Player) enderStandReady(r *world.Region, pos cube.Pos) bool {
	if r == nil || !p.nearEnderStand(pos) {
		return false
	}
	if _, owned := r.Block(pos, 0); !owned {
		return false
	}
	chunk := world.ChunkPos(int32(pos[0]), int32(pos[2])) //nolint:gosec // block coordinates fit int32
	sent, _, _ := r.ViewerChunkZone(p.viewer, chunk)
	return sent
}

func (p *Player) nearEnderStand(pos cube.Pos) bool {
	d := p.entity.Position().Sub(blockCenter(pos))
	return d.Dot(d) <= chestViewRange*chestViewRange
}
