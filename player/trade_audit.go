package player

func (h *Host) certifiedTradeBaselineRound() uint64 {
	if h == nil || h.tradeBaselineRound == nil {
		return 0
	}
	return h.tradeBaselineRound()
}

func (h *Host) TradeBaselineReady() bool { return h.certifiedTradeBaselineRound() != 0 }

func (h *Host) recordTradeAuditFailure() { h.tradeAudit.Fail() }
