package player

import (
	"github.com/google/uuid"
	"github.com/helix-bedrock/world/mcdb"
)

func (h *Host) bindDurableOwner(p *Player) bool {
	if h.durableOwners == nil || !p.Authenticated() {
		return true
	}
	account, err := uuid.Parse(p.ids.MsaID)
	if err != nil || account == uuid.Nil || account.String() != p.ids.MsaID {
		return false
	}
	epoch := durableOwnerEpoch{account: account, session: p.runtimeID}
	if !h.durableOwners.bind(epoch) {
		return false
	}
	p.durableSaveEpoch = epoch
	return true
}

func (p *Player) saveLanes() *durableOwnerLanes {
	if p.durableSaveEpoch.session == 0 {
		return nil
	}
	return p.s.durableOwners
}

func (g *durableOwnerLanes) startOrdinarySave(epoch durableOwnerEpoch) *durableSaveToken {
	g.mu.Lock()
	defer g.mu.Unlock()
	state := g.current(epoch)
	if state == nil || state.lease != nil || state.chestSave != nil || state.fenced {
		return nil
	}
	if state.saves == nil {
		state.saves = make(map[*durableSaveToken]struct{})
	}
	token := &durableSaveToken{owner: epoch}
	state.saves[token] = struct{}{}
	return token
}

func (p *Player) linkedTransferBlocked() bool {
	work := p.requests.work.open
	lanes := p.saveLanes()
	if len(work) == 0 || lanes == nil || p.entity == nil || p.window.inv == nil {
		return false
	}
	r := p.entity.Region()
	if r == nil {
		return false
	}
	c := p.windowChest(r)
	if c == nil || c.ender || !lanes.chestTransferBlocked(p.durableSaveEpoch) {
		return false
	}
	for i, next := range work {
		if !sameHolding(p.window.inv.Item(i), next) {
			return true
		}
	}
	return false
}

func (g *durableOwnerLanes) chestTransferBlocked(epoch durableOwnerEpoch) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.current(epoch)
	return s == nil || s.chestSave != nil || s.fenced || s.closing
}

func (g *durableOwnerLanes) signal() {
	if g.wake != nil {
		close(g.wake)
		g.wake = nil
	}
}

func (g *durableOwnerLanes) drainForLeave(epoch durableOwnerEpoch, stop <-chan struct{}) bool {
	for {
		g.mu.Lock()
		state := g.current(epoch)
		if state == nil {
			g.mu.Unlock()
			return false
		}
		if state.fenced {
			g.mu.Unlock()
			return false
		}
		state.closing = true
		lease := state.lease
		if lease != nil && lease.phase == durablePairPending && !lease.writing {
			lease.phase = durablePairRejected
			g.release(lease)
		}
		switch {
		case state.lease == nil && len(state.saves) == 0:
			g.mu.Unlock()
			return true
		case state.lease != nil && state.lease.phase == durablePairUnknown:
			g.mu.Unlock()
			return false
		}
		if g.wake == nil {
			g.wake = make(chan struct{})
		}
		wake := g.wake
		g.mu.Unlock()
		select {
		case <-wake:
		case <-stop:
			return false
		}
	}
}

func (p *Player) saveOwnedLinks(g *durableOwnerLanes) {
	if len(p.linkChunks) == 0 || p.entity == nil {
		return
	}
	r := p.entity.Region()
	if r == nil {
		return
	}
	if p.saveCertifiedChestTake(g, r) {
		return
	}
	token := g.startOrdinarySave(p.durableSaveEpoch)
	if token == nil {
		return
	}
	pos, rot := p.entity.Position(), p.entity.Rotation()
	p.certifiedOfferInventory = nil
	players := []mcdb.LinkedPlayer{{IDs: p.ids, Data: p.saveCopy(pos, rot)}}
	var results []<-chan error
	certifiable := true
	for _, chunk := range p.linkChunks {
		if done, ok := r.SaveLinkedResult(chunk, players); ok {
			results = append(results, done)
			continue
		}
		certifiable = false
		if !r.SaveLinked(chunk, players) && !p.save(pos, rot) {
			p.deferredAutoSave = true
		}
	}
	p.linkChunks = p.linkChunks[:0]
	if len(results) == 0 {
		g.finishSave(token, certifiable)
		return
	}
	go g.finishLinkedSaves(token, results, certifiable)
}

func (g *durableOwnerLanes) finishLinkedSaves(token *durableSaveToken, results []<-chan error, certifiable bool) {
	for _, result := range results {
		err, ok := <-result
		if !ok || err != nil {
			certifiable = false
		}
	}
	g.finishSave(token, certifiable)
}

func (p *Player) saveAfterRemoval(at lastPlace) {
	if g := p.saveLanes(); g != nil && !g.drainForLeave(p.durableSaveEpoch, p.s.shutdown) {
		return
	}
	p.save(at.pos, at.rot)
}
