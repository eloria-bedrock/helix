package world

type regionPairLease struct {
	d *Dimension
	a *Region
	b *Region
}

func (d *Dimension) tryRegionPairLease(a, b *Region) *regionPairLease {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.readyPair(a, b) {
		return nil
	}
	return d.leasePair(a, b)
}

func (d *Dimension) readyPair(a, b *Region) bool {
	return !d.held && !d.closing && len(d.parked) == 0 && a != nil && b != nil &&
		a.d == d && b.d == d && a.state == stateReady && b.state == stateReady && !a.leased && !b.leased
}

func (d *Dimension) leasePair(a, b *Region) *regionPairLease {
	a.leased, b.leased = true, true
	d.pairLeases++
	return &regionPairLease{d: d, a: a, b: b}
}

func (l *regionPairLease) release() {
	d := l.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if l.a == nil {
		return
	}
	d.releaseRegion(l.a)
	if l.b != l.a {
		d.releaseRegion(l.b)
	}
	l.a, l.b = nil, nil
	d.pairLeases--
	d.idle.Broadcast()
}

func (d *Dimension) releaseRegion(r *Region) {
	r.leased = false
	if r.leaseMissed {
		r.leaseMissed = false
		d.schedule(r)
	}
}

func anyLeased(regions []*Region) bool {
	for _, r := range regions {
		if r.leased {
			return true
		}
	}
	return false
}

func (d *Dimension) WithLeasedPlayers(a *Region, aID uint64, b *Region, bID uint64, fn func(*Entity, *Entity)) bool {
	if fn == nil || aID == 0 || bID == 0 || aID == bID {
		return false
	}
	d.mu.Lock()
	if !d.readyPair(a, b) {
		d.mu.Unlock()
		return false
	}
	one, two := a.leasedPlayer(aID), b.leasedPlayer(bID)
	if one == nil || two == nil || one == two {
		d.mu.Unlock()
		return false
	}
	lease := d.leasePair(a, b)
	d.mu.Unlock()

	defer lease.release()
	fn(one, two)
	return true
}

func (r *Region) leasedPlayer(id uint64) *Entity {
	for _, e := range r.players {
		if e.RuntimeID() == id && e.region == r && !e.gone && !e.Removed() {
			return e
		}
	}
	return nil
}
