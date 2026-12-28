package world

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"sync/atomic"

	"github.com/helix-bedrock/protocol/nbt"
	"github.com/helix-bedrock/world/chunk"
	"github.com/helix-bedrock/world/cube"
	"github.com/helix-bedrock/world/mcdb"
	"github.com/helix-bedrock/world/nbtkey"
)

type ChestCheckpointResult struct {
	Result mcdb.PlayerPairResult
	Err    error
}

const checkpointBlock = "minecraft:chest"
const chestCheckpointBudget = 4 << 20

func (r *Region) SaveChestCheckpoint(id [16]byte, first, second BlockEntity, profile mcdb.LinkedPlayer,
	binding mcdb.PlayerCheckpointBinding, prior func(mcdb.BoundPlayerCheckpointStore) (bool, error)) <-chan ChestCheckpointResult {
	if r == nil || !r.ticking.Load() || id == ([16]byte{}) || prior == nil ||
		binding.Player.MsaID == "" || profile.IDs != binding.Player || len(profile.Data) == 0 ||
		binding.SourceSlot >= 27 || binding.InventorySlot >= 36 ||
		(binding.PairBlock == nil) != (second == nil) || binding.PairBlock == nil && binding.SourceLead {
		return nil
	}
	d := r.d
	bound, ok := d.conf.Store.(mcdb.BoundPlayerCheckpointStore)
	ordinary, atomic := d.conf.Store.(mcdb.PlayerCheckpointStore)
	health, tracked := d.conf.Store.(interface{ TradePersistenceHealthy() bool })
	if !ok || !atomic || !tracked || binding.Dimension != d.conf.Dim {
		return nil
	}
	pos := checkpointChestPos(binding.Block)
	firstChunk := r.checkpointChest(pos, first)
	if firstChunk == nil || firstChunk.pos != binding.Chunk {
		return nil
	}
	chunks := []*Chunk{firstChunk}
	targets := []cube.Pos{pos}
	if binding.PairBlock != nil {
		pair := *binding.PairBlock
		binding.PairBlock = &pair
		otherPos := checkpointChestPos(pair)
		secondChunk := r.checkpointChest(otherPos, second)
		if secondChunk == nil || first == second || pos[1] != otherPos[1] ||
			!(pos[0] == otherPos[0] && adjacentChestCoordinate(pos[2], otherPos[2]) ||
				pos[2] == otherPos[2] && adjacentChestCoordinate(pos[0], otherPos[0])) {
			return nil
		}
		targets = append(targets, otherPos)
		if secondChunk != firstChunk {
			chunks = append(chunks, secondChunk)
		}
	}

	budget := chestCheckpointBudget
	columns := make([]mcdb.LinkedColumn, len(chunks))
	positions := make([]mcdb.ChunkPos, len(chunks))
	found := [2]bool{}
	for i, c := range chunks {
		snap := r.chestCheckpointColumn(c)
		if !detachChestCheckpointColumn(&snap, targets, &found, &budget) {
			return nil
		}
		positions[i] = c.pos
		columns[i] = mcdb.LinkedColumn{Dim: binding.Dimension, Pos: c.pos, Column: &snap}
	}
	if !found[0] || len(targets) == 2 && !found[1] || !detachCheckpointData(&profile.Data, &budget) {
		return nil
	}
	for _, slot := range []*mcdb.CheckpointSlotItem{&binding.SourceBefore, &binding.SourceAfter, &binding.InventoryBefore, &binding.InventoryAfter} {
		if !detachCheckpointData(&slot.Data, &budget) {
			return nil
		}
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing {
		return nil
	}
	done := make(chan ChestCheckpointResult, 1)
	for _, c := range chunks {
		c.saving.Add(1)
	}
	if !d.pool.queueChestColumns(positions, func() {
		result := ChestCheckpointResult{Result: mcdb.PlayerPairUnknown}
		defer func() {
			if recover() != nil {
				result = ChestCheckpointResult{Result: mcdb.PlayerPairUnknown, Err: errors.New("world: chest checkpoint worker panicked")}
			}
			if result.Result == mcdb.PlayerPairUnknown || result.Err != nil {
				d.failTradeAudit()
			}
			for _, c := range chunks {
				c.saving.Add(-1)
			}
			done <- result
			close(done)
		}()
		result = storeChestCheckpoint(bound, ordinary, health.TradePersistenceHealthy, prior, id, columns, profile, binding)
	}) {
		for _, c := range chunks {
			c.saving.Add(-1)
		}
		return nil
	}
	return done
}

func storeChestCheckpoint(bound mcdb.BoundPlayerCheckpointStore, ordinary mcdb.PlayerCheckpointStore,
	healthy func() bool, prior func(mcdb.BoundPlayerCheckpointStore) (bool, error), id [16]byte,
	columns []mcdb.LinkedColumn, profile mcdb.LinkedPlayer, binding mcdb.PlayerCheckpointBinding) ChestCheckpointResult {
	if !healthy() {
		return ChestCheckpointResult{mcdb.PlayerPairUnknown, errors.New("world: chest checkpoint persistence is unhealthy")}
	}
	verified, err := prior(bound)
	if err != nil {
		return ChestCheckpointResult{mcdb.PlayerPairUnknown, err}
	}
	players := []mcdb.LinkedPlayer{profile}
	if verified {
		saved, err := bound.StorePlayerCheckpointWithReceipt(id, columns, players, binding)
		if saved == mcdb.PlayerPairCommitted && err == nil {
			return ChestCheckpointResult{Result: mcdb.PlayerPairCommitted}
		}
		if saved != mcdb.PlayerPairRejected || !healthy() {
			return ChestCheckpointResult{mcdb.PlayerPairUnknown, errors.Join(errors.New("world: bound chest checkpoint was not acknowledged"), err)}
		}
	}
	saved, err := ordinary.StorePlayerCheckpoint(id, columns, players)
	if saved != mcdb.PlayerPairCommitted || err != nil {
		return ChestCheckpointResult{mcdb.PlayerPairUnknown, errors.Join(errors.New("world: chest checkpoint was not acknowledged"), err)}
	}
	return ChestCheckpointResult{Result: mcdb.PlayerPairRejected}
}

func checkpointChestPos(p [3]int32) cube.Pos { return cube.Pos{int(p[0]), int(p[1]), int(p[2])} }

func adjacentChestCoordinate(a, b int) bool {
	d := int64(a) - int64(b)
	return d == 1 || d == -1
}

func (r *Region) checkpointChest(pos cube.Pos, chest BlockEntity) *Chunk {
	value := reflect.ValueOf(chest)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return nil
	}
	key := ChunkPos(int32(pos[0]), int32(pos[2]))
	c := r.chunks[key]
	if c == nil || c.col == nil || c.col.Chunk == nil || c.discard || !r.owns(key) || c.blockEntities[pos] != chest {
		return nil
	}
	if cold, ok := chest.(ColdBlockEntity); ok && cold.Cold() {
		return nil
	}
	block, ok := r.Block(pos, 0)
	if !ok || r.d.conf.Blocks == nil || r.d.conf.Blocks.Name(block) != checkpointBlock {
		return nil
	}
	return c
}

func (r *Region) chestCheckpointColumn(c *Chunk) chunk.Column {
	snap := *c.col
	snap.Chunk = c.col.Chunk.Snapshot()
	entities, _ := r.entitiesToSave(c)
	snap.Entities = slices.Clone(entities)
	snap.KeepBlockEntities = false
	snap.BlockEntities, snap.KeepBlockEntitiesAt = c.savedBlockEntities()
	snap.ScheduledBlocks, snap.Tick = c.ticks.save(), c.ticks.clock
	snap.RandomTicks, snap.RandomTick = c.randomTicks.save(), c.randomTicks.clock
	return snap
}

func detachChestCheckpointColumn(s *chunk.Column, targets []cube.Pos, found *[2]bool, budget *int) bool {
	for i := range s.BlockEntities {
		e := &s.BlockEntities[i]
		for j, pos := range targets {
			if e.Pos != pos {
				continue
			}
			if found[j] || e.Data[nbtkey.ID] != nbtkey.BlockEntityChest || len(e.Raw) != 0 {
				return false
			}
			if len(targets) == 1 {
				for _, key := range [...]string{nbtkey.PairX, nbtkey.PairZ, nbtkey.PairLead} {
					if _, present := e.Data[key]; present {
						return false
					}
				}
			}
			found[j] = true
		}
		if !detachCheckpointData(&e.Data, budget) || !detachCheckpointBytes(&e.Raw, budget) {
			return false
		}
	}
	for i := range s.Entities {
		if !detachCheckpointData(&s.Entities[i].Data, budget) {
			return false
		}
	}
	if len(s.HeightMap) > *budget/2 || !detachCheckpointBytes(&s.BlendingData, budget) {
		return false
	}
	*budget -= len(s.HeightMap) * 2
	if *budget < 0 {
		return false
	}
	s.HeightMap = slices.Clone(s.HeightMap)
	if len(s.Extra) > 0 {
		extra := make(map[byte][]byte, len(s.Extra))
		for k, v := range s.Extra {
			if !detachCheckpointBytes(&v, budget) {
				return false
			}
			extra[k] = v
		}
		s.Extra = extra
	}
	return true
}

func detachCheckpointBytes(value *[]byte, budget *int) bool {
	if len(*value) > *budget {
		return false
	}
	*budget -= len(*value)
	*value = bytes.Clone(*value)
	return true
}

func detachCheckpointData(value *map[string]any, budget *int) bool {
	if *value == nil {
		return true
	}
	raw, err := nbt.MarshalEncoding(*value, nbt.LittleEndian)
	if err != nil || len(raw) > *budget {
		return false
	}
	var detached map[string]any
	if err := nbt.UnmarshalEncoding(raw, &detached, nbt.LittleEndian); err != nil {
		return false
	}
	*budget -= len(raw)
	*value = detached
	return true
}

type chestColumnBatch struct {
	count int
	ready [2]*chain
	job   func()
}

func (p *pool) queueChestColumns(positions []mcdb.ChunkPos, job func()) bool {
	if len(positions) == 0 || len(positions) > 2 || len(positions) == 2 && positions[0] == positions[1] || job == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	batch := &chestColumnBatch{count: len(positions), job: job}
	for _, pos := range positions {
		c := p.chains[pos]
		if c == nil {
			c = p.newChain(pos)
		}
		c.jobs = append(c.jobs, poolJob{prio: prioSave, chest: batch})
		p.raiseLocked(c, prioSave)
		if !c.busy && c.idx < 0 {
			p.push(c)
		}
	}
	p.cond.Broadcast()
	return true
}

func (p *pool) arriveChestColumn(c *chain, b *chestColumnBatch) {
	if b.ready[0] == nil {
		b.ready[0] = c
		if b.count == 2 {
			return
		}
	} else {
		b.ready[1] = c
	}
	p.mu.Unlock()
	b.job()
	p.mu.Lock()
	for _, c := range b.ready[:b.count] {
		c.busy = false
		p.finished(c)
	}
}

type TradeSaveAudit struct {
	failed atomic.Bool
}

func (a *TradeSaveAudit) Fail() {
	if a != nil {
		a.failed.Store(true)
	}
}

func (a *TradeSaveAudit) Failed() bool { return a != nil && a.failed.Load() }

func (d *Dimension) failTradeAudit() { d.conf.TradeAudit.Fail() }

func (d *Dimension) catchTradeAuditPanic() {
	if problem := recover(); problem != nil {
		d.failTradeAudit()
		panic(problem)
	}
}

func (d *Dimension) checkTradeAuditDrain(r *Region) {
	if d.conf.TradeAudit == nil {
		return
	}
	r.inMu.Lock()
	pending := len(r.in) > 0
	r.inMu.Unlock()
	if pending || len(r.awaiting) > 0 || len(r.leaving) > 0 {
		d.failTradeAudit()
	}
}

func (e *Entity) TradeReady(ids mcdb.PlayerIDs) bool {
	return e.tied == nil && e.tradeIdle(ids, nil)
}
func (e *Entity) ChestTradeReady(ids mcdb.PlayerIDs, positions []mcdb.ChunkPos) bool {
	g := e.tied
	if g == nil || len(g.players) != 1 || g.players[0] != e || len(g.passages) != 0 || len(g.chunks) != len(positions) {
		return false
	}
	for _, c := range g.chunks {
		if !slices.Contains(positions, c.pos) || c.saving.Load() != 0 {
			return false
		}
	}
	return e.tradeIdle(ids, positions)
}
func (e *Entity) tradeIdle(ids mcdb.PlayerIDs, positions []mcdb.ChunkPos) bool {
	if e.region == nil {
		return false
	}
	conf := &e.region.d.conf
	s := conf.PlayerSaves
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.players[lastingIDs(ids)] != nil {
		return false
	}
	for _, pos := range positions {
		if s.chunks[tiedPos{conf.Dim, pos}] != nil {
			return false
		}
	}
	return true
}
