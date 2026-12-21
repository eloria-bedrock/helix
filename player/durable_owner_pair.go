package player

import (
	"errors"

	"github.com/google/uuid"
	"github.com/helix-bedrock/world/mcdb"
)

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
