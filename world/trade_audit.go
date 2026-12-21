package world

import "sync/atomic"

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
