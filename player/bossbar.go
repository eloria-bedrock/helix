package player

import (
	"github.com/helix-bedrock/protocol/packet"
)

// BossBar is a bar across the top of a player's screen with a title above it, as a boss shows.
type BossBar struct {
	Title string
	// Progress is how full the bar is, from 0 to 1.
	Progress float32
	// Colour is the bar's colour, one of the BossBar colours (BossBarPink to BossBarWhite).
	Colour uint8
}

// The colours a boss bar can be.
const (
	BossBarPink uint8 = iota
	BossBarBlue
	BossBarRed
	BossBarGreen
	BossBarYellow
	BossBarPurple
	BossBarRebeccaPurple
	BossBarWhite
)

// ShowBossBar shows the player a boss bar of its own, or changes the one shown: a player has
// one bar from plugins, which bosses' bars show beside. Runs: the player's region.
func (p *Player) ShowBossBar(b BossBar) {
	b.Progress = min(max(b.Progress, 0), 1)
	screen := p.portal.loadingScreen
	shown := p.bossBar && p.bossBarScreen == screen
	previous := p.bossBarState
	if shown && previous == b {
		return
	}
	base := packet.BossEvent{
		BossEntityUniqueID: p.uniqueID, BossBarTitle: b.Title, HealthPercentage: b.Progress, Colour: b.Colour,
	}
	if !shown {
		base.EventType = packet.BossEventShow
		if !p.send(&base) {
			return
		}
	} else {
		if previous.Progress != b.Progress {
			update := base
			update.EventType = packet.BossEventHealthPercentage
			if !p.send(&update) {
				return
			}
		}
		if previous.Title != b.Title {
			update := base
			update.EventType = packet.BossEventTitle
			if !p.send(&update) {
				return
			}
		}
		if previous.Colour != b.Colour {
			update := base
			update.EventType = packet.BossEventTexture
			if !p.send(&update) {
				return
			}
		}
	}
	p.bossBar = true
	p.bossBarState = b
	p.bossBarScreen = screen
	p.flush()
}

// HideBossBar takes the player's own boss bar away. Runs: the player's region.
func (p *Player) HideBossBar() {
	if !p.bossBar {
		return
	}
	p.bossBar = false
	p.bossBarState = BossBar{}
	p.bossBarScreen = 0
	p.send(&packet.BossEvent{BossEntityUniqueID: p.uniqueID, EventType: packet.BossEventHide})
	p.flush()
}
