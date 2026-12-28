package helix

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	"github.com/helix-bedrock/helix/world"
	"github.com/helix-bedrock/world/hxdb"
	"github.com/helix-bedrock/world/mcdb"
)

const tradeAuditEpochKey = "helix:trade_audit_epoch_v1"
const tradeAuditSealName = ".helix-trade-audit"

type tradeAuditRun struct {
	db       *hxdb.DB
	audit    *world.TradeSaveAudit
	epoch    uuid.UUID
	baseline uint64
	seal     string
	draining bool
}

func (s *Server) beginTradeAudit(db *hxdb.DB) error {
	conf := s.conf.Storage.TradeAudit
	if conf == nil {
		return nil
	}
	if s.conf.Storage.World != nil || s.conf.Storage.Players != nil {
		return errors.New("helix: trade audit requires native HxDB for both world and players")
	}
	if conf.Automatic && conf.PriorRound != 0 {
		return errors.New("helix: automatic and explicit trade rounds are mutually exclusive")
	}
	if conf.PriorRound != 0 && !s.conf.OnlineMode {
		return errors.New("helix: exchange requires authenticated online mode")
	}
	mode := *conf
	mode.Automatic = mode.Automatic && s.conf.OnlineMode
	run, err := openTradeAudit(db, mode, &s.audit)
	if err == nil {
		s.tradeAudit = run

	}
	return err
}

func openTradeAudit(db *hxdb.DB, conf TradeAuditConfig, audit *world.TradeSaveAudit) (*tradeAuditRun, error) {
	if db == nil || !db.TradePersistenceHealthy() {
		return nil, errors.New("helix: native trade storage is not healthy")
	}
	epoch, err := uuid.NewRandom()
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(db.Dir())
	if err != nil {
		return nil, err
	}
	r := &tradeAuditRun{audit: audit, db: db, epoch: epoch, seal: filepath.Join(dir, tradeAuditSealName)}
	if conf.Automatic && conf.PriorRound != 0 {
		return nil, errors.New("helix: automatic and explicit trade rounds are mutually exclusive")
	}
	if conf.Automatic || conf.PriorRound != 0 {
		prior, err := latestTradeAuditRound(db, r.seal)
		if err != nil {
			if !conf.Automatic {
				return nil, err
			}
			r.audit.Fail()
		}
		if conf.PriorRound != 0 && prior != conf.PriorRound {
			return nil, errors.New("helix: requested trade round is not the latest clean audited cutoff")
		}
		r.baseline = prior
	}
	// Invalidate the prior seal durably before admitting any new player or mutating the world.
	if err = db.StoreLevel(tradeAuditEpochKey, epoch[:]); err != nil {
		return nil, err
	}
	if err = db.Flush(); err != nil {
		return nil, err
	}
	return r, nil
}

func latestTradeAuditRound(db *hxdb.DB, seal string) (uint64, error) {
	previous, err := db.LoadLevel(tradeAuditEpochKey)
	if errors.Is(err, mcdb.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	id, err := uuid.FromBytes(previous)
	round := db.World().Store().Round()
	if err != nil || id == uuid.Nil || round == 0 {
		return 0, nil
	}
	matches, err := matchTradeAuditSeal(seal, id, round)
	if err != nil || !matches {
		return 0, err
	}
	return round, nil
}

func matchTradeAuditSeal(path string, epoch uuid.UUID, round uint64) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 25))
	if err != nil {
		return false, err
	}
	return len(b) == 24 && bytes.Equal(b[:16], epoch[:]) && binary.LittleEndian.Uint64(b[16:]) == round, nil
}

func (r *tradeAuditRun) authorizedRound() uint64 {
	if r == nil || r.audit.Failed() || !r.db.TradePersistenceHealthy() {
		return 0
	}
	return r.baseline
}

func (s *Server) finishTradeAudit(ctx context.Context, runErr *error) {
	r := s.tradeAudit
	if r == nil || *runErr != nil || ctx.Err() == nil || !r.draining ||
		r.audit.Failed() || s.crash.Load() != nil {
		return
	}
	if err := r.sealAfterClose(); err != nil {
		*runErr = errors.Join(*runErr, err)
		return
	}
	s.log.Info("Trade audit checkpoint sealed", "round", r.db.World().Store().Round())
}

func (r *tradeAuditRun) sealAfterClose() error {
	round := r.db.World().Store().Round()
	if round == 0 || r.audit.Failed() || !r.db.TradePersistenceHealthy() {
		return errors.New("helix: cannot seal incomplete trade audit")
	}
	b := binary.LittleEndian.AppendUint64(append([]byte(nil), r.epoch[:]...), round)
	f, err := os.CreateTemp(filepath.Dir(r.seal), tradeAuditSealName+"-")
	if err != nil {
		return err
	}
	path := f.Name()
	defer os.Remove(path)
	if _, err := f.Write(b); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(path, r.seal)
}
