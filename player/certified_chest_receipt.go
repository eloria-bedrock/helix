package player

import (
	"bytes"
	"github.com/google/uuid"
	"github.com/helix-bedrock/helix/world"
	"github.com/helix-bedrock/protocol/packet"
	"slices"

	"github.com/helix-bedrock/protocol/nbt"
	"github.com/helix-bedrock/world/hxdb"
	"github.com/helix-bedrock/world/mcdb"
)

func (g *durableOwnerLanes) startChestSave(epoch durableOwnerEpoch) *durableSaveToken {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.current(epoch)
	if s == nil || s.failed || s.closing || s.fenced || s.lease != nil || len(s.saves) != 0 {
		return nil
	}
	token := &durableSaveToken{owner: epoch}
	s.saves = map[*durableSaveToken]struct{}{token: {}}
	s.chestSave = token
	return token
}

func (g *durableOwnerLanes) finishChestSave(token *durableSaveToken, uncertain bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if token == nil {
		return false
	}
	s := g.current(token.owner)
	if s == nil || s.chestSave != token {
		return false
	}
	delete(s.saves, token)
	s.chestSave = nil
	if uncertain {
		s.fenced, s.failed = true, true
	}
	g.signal()
	return true
}

func (p *Player) acceptCertifiedChestReceipt(epoch durableOwnerEpoch, id [16]byte, binding mcdb.PlayerCheckpointBinding, inventoryNetID int32) bool {
	if p == nil || p.durableSaveEpoch != epoch || !p.EnableCertifiedTrade() || p.entity == nil ||
		p.dead() || p.moving != nil || p.broken.Load() || id == ([16]byte{}) || binding.Player != p.ids ||
		binding.InventoryAfter.Empty || int(binding.InventorySlot) >= inventorySize || inventoryNetID <= 0 {
		return false
	}
	slot := int(binding.InventorySlot)
	stack := p.inventory.main[slot]
	if stack.netID != inventoryNetID || !p.tradeStackAllowed(stack) {
		return false
	}
	after, err := nbt.MarshalEncoding(binding.InventoryAfter.Data, nbt.LittleEndian)
	if err != nil || len(after) == 0 || len(after) > 32<<10 {
		return false
	}
	actual, err := nbt.MarshalEncoding(stack.nbt(0, false), nbt.LittleEndian)
	if err != nil || !bytes.Equal(after, actual) {
		return false
	}
	db, ok := p.s.playerStore.(*hxdb.DB)
	if !ok || db == nil || !db.TradePersistenceHealthy() {
		return false
	}
	ok, err = db.VerifyCurrentPlayerCheckpointReceipt(id, binding)
	if err != nil {
		p.s.recordTradeAuditFailure()
		return false
	}
	if !ok {
		return false
	}
	offer := TradeOffer{
		player: p, slot: slot, id: inventoryNetID, record: actual,
		source: mcdb.CertifiedPairOffer{Slot: uint8(slot), Record: actual, ReceiptID: id, Receipt: &binding},
	}
	if _, visible := offer.PreviewItem(); !visible {
		return false
	}
	var certified auditedOfferInventory
	certified[slot] = offer
	p.certifiedOfferInventory = &certified
	return true
}
func (p *Player) saveCertifiedChestTake(g *durableOwnerLanes, r *world.Region) bool {
	take := p.requests.acceptedChestTake
	p.requests.acceptedChestTake = nil
	if take == nil || !p.EnableCertifiedTrade() || take.region != r || take.entity != p.entity ||
		take.binding.Player != p.ids || !p.nativeTakeWindowCurrent(take) || take.inventoryNetID <= 0 {
		return false
	}
	binding := take.binding
	slot := int(binding.InventorySlot)
	if slot >= inventorySize || p.inventory.main[slot].netID != take.inventoryNetID ||
		!nativeTakeItemMatches(p.inventory.main[slot], binding.InventoryAfter) ||
		!nativeTakeItemMatches(take.sourceInventory.Item(take.sourceWindowSlot), binding.SourceAfter) ||
		!p.matchesCertifiedChestLinks(binding) {
		return false
	}
	db, ok := p.s.playerStore.(*hxdb.DB)
	round := p.s.certifiedTradeBaselineRound()
	if !ok || db == nil || !db.TradePersistenceHealthy() || round == 0 {
		return false
	}
	epoch := p.durableSaveEpoch
	token := g.startChestSave(epoch)
	if token == nil {
		return false
	}
	returnToken := true
	defer func() {
		if returnToken {
			g.finishChestSave(token, false)
		}
	}()
	requestID, err := uuid.NewRandom()
	if err != nil {
		return false
	}
	profile, err := nbt.MarshalEncoding(p.saveCopy(p.entity.Position(), p.entity.Rotation()), nbt.LittleEndian)
	if err != nil {
		return false
	}
	var frozen map[string]any
	if err = nbt.UnmarshalEncoding(profile, &frozen, nbt.LittleEndian); err != nil {
		return false
	}
	var second world.BlockEntity
	if take.pair != nil {
		second = take.pair
	}
	prior := func(store mcdb.BoundPlayerCheckpointStore) (bool, error) {
		if other, ok := store.(*hxdb.DB); !ok || other != db {
			return false, nil
		}
		return equalAuditedChestSource(db, round, binding)
	}
	done := r.SaveChestCheckpoint(requestID, take.source, second, mcdb.LinkedPlayer{IDs: p.ids, Data: frozen}, binding, prior)
	if done == nil {
		return false
	}
	returnToken = false
	p.linkChunks = p.linkChunks[:0]
	p.certifiedOfferInventory = nil
	go p.finishCertifiedChestTake(g, token, done, epoch, requestID, binding, take.inventoryNetID)
	return true
}

func (p *Player) matchesCertifiedChestLinks(b mcdb.PlayerCheckpointBinding) bool {
	want := [2]mcdb.ChunkPos{b.Chunk, b.Chunk}
	n := 1
	if b.PairBlock != nil {
		chunk := world.ChunkPos((*b.PairBlock)[0], (*b.PairBlock)[2])
		if chunk != b.Chunk {
			want[1], n = chunk, 2
		}
	}
	if len(p.linkChunks) != n {
		return false
	}
	for i := 0; i < n; i++ {
		if !slices.Contains(p.linkChunks, want[i]) {
			return false
		}
	}
	return true
}

func equalAuditedChestSource(db *hxdb.DB, round uint64, binding mcdb.PlayerCheckpointBinding) (bool, error) {
	cutoff, err := db.CaptureChestSourceCutoff(round)
	if err != nil {
		return false, err
	}
	ref := mcdb.ChestSourceRef{
		Dimension: binding.Dimension, Chunk: binding.Chunk, Block: binding.Block, Slot: binding.SourceSlot,
	}
	var stored mcdb.CheckpointSlotItem
	var found bool
	if binding.PairBlock == nil {
		stored, found, err = db.ReadChestSourceAtCutoff(cutoff, ref)
	} else {
		stored, found, err = db.ReadPairedChestSourceAtCutoff(cutoff, mcdb.PairedChestSourceRef{
			Source: ref, OtherBlock: *binding.PairBlock, SourceLead: binding.SourceLead,
		})
	}
	if err != nil || !found || stored.Empty || binding.SourceBefore.Empty {
		return false, err
	}
	a, err := nbt.MarshalEncoding(stored.Data, nbt.LittleEndian)
	if err != nil {
		return false, err
	}
	b, err := nbt.MarshalEncoding(binding.SourceBefore.Data, nbt.LittleEndian)
	return err == nil && bytes.Equal(a, b), err
}

func (p *Player) finishCertifiedChestTake(g *durableOwnerLanes, token *durableSaveToken, done <-chan world.ChestCheckpointResult,
	epoch durableOwnerEpoch, id [16]byte, binding mcdb.PlayerCheckpointBinding, inventoryNetID int32) {
	result, ok := <-done
	known := ok && (result.Result == mcdb.PlayerPairCommitted || (result.Result == mcdb.PlayerPairRejected && result.Err == nil))
	if !g.finishChestSave(token, !known) {
		p.s.recordTradeAuditFailure()
		return
	}
	if !known {
		p.s.recordTradeAuditFailure()
		if p.conn != nil {
			p.s.refuse(p.conn, packet.DisconnectReasonUnrecoverableError)
		}
		return
	}
	if result.Err != nil {
		p.s.recordTradeAuditFailure()
		return
	}
	if result.Result == mcdb.PlayerPairCommitted {
		p.Run(func(owner *Player) {
			owner.acceptCertifiedChestReceipt(epoch, id, binding, inventoryNetID)
		})
	}
}
