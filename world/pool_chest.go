package world

import "github.com/helix-bedrock/world/mcdb"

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
