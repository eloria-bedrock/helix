package player

import (
	"errors"
	"github.com/google/uuid"
	"github.com/helix-bedrock/world/mcdb"
	"sync"
)

type durableOwnerEpoch struct {
	account [16]byte
	session uint64
}

type durableSaveToken struct {
	owner durableOwnerEpoch
}

type durablePairState uint8

const (
	durablePairPending durablePairState = iota
	durablePairRejected
	durablePairCommitted
	durablePairUnknown
)

type durablePairLease struct {
	owners  [2]durableOwnerEpoch
	phase   durablePairState
	writing bool
	ack     [2]bool
}

type durableOwnerState struct {
	epoch     durableOwnerEpoch
	saves     map[*durableSaveToken]struct{}
	lease     *durablePairLease
	failed    bool
	closing   bool
	chestSave *durableSaveToken
	fenced    bool
}

type durableOwnerLanes struct {
	mu     sync.Mutex
	owners map[[16]byte]*durableOwnerState
	wake   chan struct{}
}

func (g *durableOwnerLanes) bind(epoch durableOwnerEpoch) bool {
	if epoch.account == ([16]byte{}) || epoch.session == 0 {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.owners[epoch.account] != nil {
		return false
	}
	if g.owners == nil {
		g.owners = make(map[[16]byte]*durableOwnerState)
	}
	g.owners[epoch.account] = &durableOwnerState{epoch: epoch}
	return true
}

func (g *durableOwnerLanes) unbind(epoch durableOwnerEpoch) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	state := g.current(epoch)
	if state == nil || state.lease != nil || len(state.saves) != 0 || state.failed {
		return false
	}
	delete(g.owners, epoch.account)
	return true
}

func (g *durableOwnerLanes) startSave(epoch durableOwnerEpoch) *durableSaveToken {
	g.mu.Lock()
	defer g.mu.Unlock()
	state := g.current(epoch)
	if state == nil || state.lease != nil || state.failed {
		return nil
	}
	if state.saves == nil {
		state.saves = make(map[*durableSaveToken]struct{})
	}
	token := &durableSaveToken{owner: epoch}
	state.saves[token] = struct{}{}
	return token
}

func (g *durableOwnerLanes) finishSave(token *durableSaveToken, durable bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if token == nil {
		return false
	}
	state := g.current(token.owner)
	if state == nil {
		return false
	}
	if _, ok := state.saves[token]; !ok {
		return false
	}
	delete(state.saves, token)
	state.failed = state.failed || !durable
	g.signal()
	return true
}

func (g *durableOwnerLanes) reserve(owners [2]durableOwnerEpoch) *durablePairLease {
	if owners[0].account == owners[1].account {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var states [2]*durableOwnerState
	for i, epoch := range owners {
		state := g.current(epoch)
		if state == nil || state.failed || state.closing || state.lease != nil || len(state.saves) != 0 {
			return nil
		}
		states[i] = state
	}
	lease := &durablePairLease{owners: owners}
	for _, state := range states {
		state.lease = lease
	}
	return lease
}

func (g *durableOwnerLanes) outcome(lease *durablePairLease, phase durablePairState) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.holds(lease) || lease.phase != durablePairPending ||
		(phase != durablePairRejected && phase != durablePairCommitted && phase != durablePairUnknown) {
		return false
	}
	lease.phase = phase
	g.signal()
	if phase == durablePairRejected {
		g.release(lease)
	}
	return true
}

func (g *durableOwnerLanes) applied(lease *durablePairLease, epoch durableOwnerEpoch) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.holds(lease) || lease.phase != durablePairCommitted {
		return false
	}
	for i, owner := range lease.owners {
		if owner != epoch || lease.ack[i] {
			continue
		}
		lease.ack[i] = true
		if lease.ack[0] && lease.ack[1] {
			g.release(lease)
		}
		return true
	}
	return false
}

func (g *durableOwnerLanes) current(epoch durableOwnerEpoch) *durableOwnerState {
	state := g.owners[epoch.account]
	if state == nil || state.epoch != epoch {
		return nil
	}
	return state
}

func (g *durableOwnerLanes) holds(lease *durablePairLease) bool {
	if lease == nil {
		return false
	}
	for _, owner := range lease.owners {
		if state := g.current(owner); state == nil || state.lease != lease {
			return false
		}
	}
	return true
}

func (g *durableOwnerLanes) release(lease *durablePairLease) {
	for _, owner := range lease.owners {
		g.current(owner).lease = nil
	}
	g.signal()
}

type certifiedOwnerPairStore interface {
	StoreCertifiedPlayerPair([16]byte, [2]mcdb.LinkedPlayer, [2]mcdb.CertifiedPairOffer) (mcdb.PlayerPairResult, error)
}

type certifiedOwnerPairWrite struct {
	id      [16]byte
	players [2]mcdb.LinkedPlayer
	sources [2]mcdb.CertifiedPairOffer
}

func (g *durableOwnerLanes) persistPair(lease *durablePairLease, store certifiedOwnerPairStore, request certifiedOwnerPairWrite) (mcdb.PlayerPairResult, error) {
	if !g.beginPairWrite(lease, store, request) {
		return mcdb.PlayerPairRejected, errors.New("certified owner pair write not admitted")
	}

	completed := false
	defer func() {
		if !completed {
			g.outcome(lease, durablePairUnknown)
		}
	}()
	result, err := store.StoreCertifiedPlayerPair(request.id, request.players, request.sources)
	switch result {
	case mcdb.PlayerPairCommitted:
		completed = g.outcome(lease, durablePairCommitted)
	case mcdb.PlayerPairRejected:
		completed = g.outcome(lease, durablePairRejected)
	default:
		result = mcdb.PlayerPairUnknown
		completed = g.outcome(lease, durablePairUnknown)
	}
	if !completed {
		return mcdb.PlayerPairUnknown, errors.Join(err, errors.New("certified owner pair outcome not recorded"))
	}
	return result, err
}

func (g *durableOwnerLanes) beginPairWrite(lease *durablePairLease, store certifiedOwnerPairStore, request certifiedOwnerPairWrite) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.holds(lease) || lease.phase != durablePairPending || lease.writing {
		return false
	}
	if store == nil || request.id == ([16]byte{}) {
		lease.phase = durablePairRejected
		g.release(lease)
		return false
	}
	for i, p := range request.players {
		account, err := uuid.Parse(p.IDs.MsaID)
		source := request.sources[i]
		fromBaseline := source.BaselineRound != 0 && source.ReceiptID == ([16]byte{}) && source.Receipt == nil
		fromReceipt := source.BaselineRound == 0 && source.ReceiptID != ([16]byte{}) && source.Receipt != nil
		if err != nil || account == uuid.Nil || [16]byte(account) != lease.owners[i].account ||
			len(source.Record) == 0 || (!fromBaseline && !fromReceipt) {
			lease.phase = durablePairRejected
			g.release(lease)
			return false
		}
	}
	lease.writing = true
	return true
}
