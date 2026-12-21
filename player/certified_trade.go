package player

import (
	"bytes"
	"errors"
	"maps"
	"reflect"

	"github.com/helix-bedrock/helix/world"
	"github.com/helix-bedrock/protocol/nbt"
	"github.com/helix-bedrock/protocol/packet"
	"github.com/helix-bedrock/world/hxdb"
	"github.com/helix-bedrock/world/mcdb"
	"github.com/helix-bedrock/world/nbtkey"
)

var errTradeOwnersBusy = errors.New("certified trade owners are not ready")
var errCertifiedTradeDeclined = errors.New("certified trade offer is unavailable")
var errCertifiedTradeUnknown = errors.New("certified trade outcome requires recovery")

type TradeOffer struct {
	player *Player
	slot   int
	id     int32
	record []byte
	source mcdb.CertifiedPairOffer
}

type auditedOfferInventory [inventorySize]TradeOffer

func (o TradeOffer) SameCertifiedOffer(other TradeOffer) bool {
	return o.player != nil && o.player == other.player && o.slot == other.slot && o.id != 0 && o.id == other.id &&
		o.source.BaselineRound == other.source.BaselineRound && o.source.ReceiptID == other.source.ReceiptID &&
		bytes.Equal(o.record, other.record)
}

func TradeOwnersBusy(err error) bool { return errors.Is(err, errTradeOwnersBusy) }

func (p *Player) EnableCertifiedTrade() bool {
	return p != nil && p.Authenticated() && p.XUID() != "" && p.saveLanes() != nil &&
		p.s.TradeBaselineReady() && !p.Left() && !p.leaving.Load()
}

func (p *Player) InspectCertifiedTradeOffer(slot int) (TradeOffer, bool) {
	if !p.EnableCertifiedTrade() || p.certifiedOfferInventory == nil || slot < 0 || slot >= inventorySize {
		return TradeOffer{}, false
	}
	offer := p.certifiedOfferInventory[slot]
	fromBaseline := offer.source.BaselineRound != 0 && offer.source.BaselineRound == p.s.certifiedTradeBaselineRound()
	fromReceipt := offer.source.BaselineRound == 0 && offer.source.ReceiptID != ([16]byte{}) && offer.source.Receipt != nil
	if offer.player != p || offer.id == 0 || (!fromBaseline && !fromReceipt) {
		return TradeOffer{}, false
	}
	s := p.inventory.main[slot]
	raw, err := nbt.MarshalEncoding(s.nbt(0, false), nbt.LittleEndian)
	if err != nil || s.netID != offer.id || !p.tradeStackAllowed(s) || !bytes.Equal(raw, offer.record) {
		return TradeOffer{}, false
	}
	if _, ok := offer.PreviewItem(); !ok {
		return TradeOffer{}, false
	}
	return offer, true
}

func (p *Player) observeCertifiedTradeInventory(actual map[string]any) {
	if !p.EnableCertifiedTrade() || p.initialised.Load() || p.entity != nil || p.dead() {
		return
	}
	round := p.s.certifiedTradeBaselineRound()
	db, ok := p.s.playerStore.(*hxdb.DB)
	if !ok || db == nil || round == 0 {
		return
	}
	snapshot, found, err := db.LoadAuditedBaselinePlayer(p.ids, round)
	if err != nil || !found || !reflect.DeepEqual(snapshot, actual) {
		return
	}
	var sources [inventorySize]map[string]any
	for _, entry := range compounds(snapshot["Inventory"]) {
		slot, ok := entry[nbtkey.Slot].(uint8)
		if !ok || int(slot) >= inventorySize || sources[slot] != nil {
			return
		}
		record := maps.Clone(entry)
		delete(record, nbtkey.Slot)
		sources[slot] = record
	}
	var approved auditedOfferInventory
	budget := 32 << 10
	for slot, stack := range p.inventory.main {
		if sources[slot] == nil || stack.netID == 0 || !p.tradeStackAllowed(stack) {
			continue
		}
		before, err := nbt.MarshalEncoding(sources[slot], nbt.LittleEndian)
		got, other := nbt.MarshalEncoding(stack.nbt(0, false), nbt.LittleEndian)
		if err != nil || other != nil || len(before) == 0 || !bytes.Equal(before, got) {
			continue
		}
		budget -= len(before)
		if budget < 0 {
			return
		}
		approved[slot] = TradeOffer{
			player: p, slot: slot, id: stack.netID, record: before,
			source: mcdb.CertifiedPairOffer{BaselineRound: round, Slot: uint8(slot), Record: before},
		}
	}
	p.certifiedOfferInventory = &approved
}

func (p *Player) tradeStackAllowed(stack ItemStack) bool {
	return !stack.Empty() && stack.Count <= stack.maxStack(p.s.reg) && tradeStackStable(stack)
}

func tradeStackStable(stack ItemStack) bool {
	return tagHolder(stack.Tag) == nil && pagesHolder(stack.Tag) == nil && len(stack.stored) == 0
}

func (h *Host) CommitCertifiedTrade(d *world.Dimension, regions [2]*world.Region, offers [2]TradeOffer, menus [2]*Menu, id [16]byte,
	authorize func(func() bool) bool) (mcdb.PlayerPairResult, error) {
	a, b := offers[0].player, offers[1].player
	if h == nil || d == nil || a == nil || b == nil || a == b || a.s != h || b.s != h || !a.EnableCertifiedTrade() ||
		!b.EnableCertifiedTrade() || menus[0] == nil || menus[1] == nil || menus[0] == menus[1] || authorize == nil ||
		id == ([16]byte{}) || regions[0] == nil || regions[1] == nil || regions[0].Dimension() != d || regions[1].Dimension() != d {
		return mcdb.PlayerPairRejected, errCertifiedTradeDeclined
	}
	result, err := mcdb.PlayerPairRejected, errTradeOwnersBusy
	if d.WithLeasedPlayers(regions[0], a.runtimeID, regions[1], b.runtimeID, func(one, two *world.Entity) {
		result, err = h.commitOwnedCertifiedTrade([2]*world.Entity{one, two}, offers, menus, id, authorize)
	}) && result == mcdb.PlayerPairUnknown {
		for _, p := range [2]*Player{a, b} {
			if p.conn != nil {
				go h.refuse(p.conn, packet.DisconnectReasonUnrecoverableError)
			}
		}
	}
	return result, err
}

func (h *Host) commitOwnedCertifiedTrade(owners [2]*world.Entity, offers [2]TradeOffer, menus [2]*Menu, id [16]byte,
	authorize func(func() bool) bool) (mcdb.PlayerPairResult, error) {
	store, ok := h.playerStore.(*hxdb.DB)
	if !ok || store == nil || !store.TradePersistenceHealthy() || h.durableOwners == nil {
		return mcdb.PlayerPairRejected, errCertifiedTradeDeclined
	}
	validate := func() bool {
		for i, o := range offers {
			p, e := o.player, owners[i]
			if p == nil || e == nil || e.Owner() != p || p.entity != e || e.Removed() || p.broken.Load() ||
				p.leaving.Load() || p.dim == nil || p.dim != offers[1-i].player.dim || len(p.linkChunks) != 0 ||
				p.window.menu != menus[i] || !menus[i].readOnly || !menus[i].readOnlyShown ||
				!p.readOnlyMenuReady() {
				return false
			}
			current, ok := p.InspectCertifiedTradeOffer(o.slot)
			if !ok || !current.SameCertifiedOffer(o) {
				return false
			}
		}
		return true
	}
	if !validate() {
		return mcdb.PlayerPairRejected, errCertifiedTradeDeclined
	}
	var incoming [2]ItemStack
	request := certifiedOwnerPairWrite{id: id}
	for i, o := range offers {
		received, visible := offers[1-i].PreviewItem()
		if !visible || !o.player.tradeStackAllowed(received) {
			return mcdb.PlayerPairRejected, errCertifiedTradeDeclined
		}
		incoming[i] = received
		old, found, err := store.LoadPlayer(o.player.ids)
		if err != nil || !found {
			return mcdb.PlayerPairRejected, errors.Join(errCertifiedTradeDeclined, err)
		}
		next, err := applyDurableTradeSlot(old, o.slot, o.record, offers[1-i].record)
		if err != nil {
			return mcdb.PlayerPairRejected, err
		}
		request.players[i] = mcdb.LinkedPlayer{IDs: o.player.ids, Data: next}
		request.sources[i] = o.source
	}
	g := h.durableOwners
	var leased *durablePairLease
	if !authorize(func() bool {
		if leased != nil || !validate() {
			return false
		}
		leased = g.reserve([2]durableOwnerEpoch{offers[0].player.durableSaveEpoch, offers[1].player.durableSaveEpoch})
		return leased != nil
	}) || leased == nil {
		if leased != nil {
			g.outcome(leased, durablePairRejected)
		}
		return mcdb.PlayerPairRejected, errCertifiedTradeDeclined
	}
	terminal := false
	defer func() {
		if !terminal {
			h.recordTradeAuditFailure()
			g.quarantinePair(leased)
			for _, entity := range owners {
				entity.Remove()
			}
		}
	}()
	result, err := h.storeAndApplyCertifiedPair(store, g, leased, offers, request, incoming)
	switch result {
	case mcdb.PlayerPairRejected:
		terminal = true
	case mcdb.PlayerPairCommitted:
		terminal = true
		for _, o := range offers {
			o.player.sendSlot(o.slot)
			o.player.sendEquipment()
			o.player.flush()
		}
	default:
		return mcdb.PlayerPairUnknown, errors.Join(err, errCertifiedTradeUnknown)
	}
	return result, err
}

func (h *Host) storeAndApplyCertifiedPair(store certifiedOwnerPairStore, lanes *durableOwnerLanes, lease *durablePairLease, offers [2]TradeOffer,
	request certifiedOwnerPairWrite, incoming [2]ItemStack) (mcdb.PlayerPairResult, error) {
	if lease == nil || lanes == nil {
		return mcdb.PlayerPairRejected, errCertifiedTradeDeclined
	}
	for i, o := range offers {
		if o.player == nil || o.player.s != h || o.slot < 0 || o.slot >= len(o.player.inventory.main) ||
			incoming[i].Empty() || o.player.durableSaveEpoch != lease.owners[i] {
			lanes.outcome(lease, durablePairRejected)
			return mcdb.PlayerPairRejected, errCertifiedTradeDeclined
		}
	}
	result, err := lanes.persistPair(lease, store, request)
	if result != mcdb.PlayerPairCommitted {
		return result, err
	}
	for i, o := range offers {
		o.player.certifiedOfferInventory = nil
		o.player.inventory.main[o.slot] = h.freshStack(incoming[i])
	}
	if !lanes.applied(lease, offers[0].player.durableSaveEpoch) || !lanes.applied(lease, offers[1].player.durableSaveEpoch) {
		return mcdb.PlayerPairUnknown, errors.Join(err, errCertifiedTradeUnknown)
	}
	return result, err
}

func (g *durableOwnerLanes) quarantinePair(lease *durablePairLease) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.holds(lease) && lease.phase != durablePairRejected {
		lease.phase = durablePairUnknown
		g.signal()
	}
}

func (p *Player) invalidateCertifiedTradeSlot(slot int) {
	if p.certifiedOfferInventory != nil && slot >= 0 && slot < inventorySize {
		p.certifiedOfferInventory[slot] = TradeOffer{}
	}
}
