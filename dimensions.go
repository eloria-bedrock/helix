package helix

import (
	"errors"
	"fmt"

	"github.com/helix-bedrock/helix/server/registry"
	"github.com/helix-bedrock/helix/world"
	"github.com/helix-bedrock/world/mcdb"
)

// Dimension is a world the server opens beside the overworld, the Nether and the End,
// such as a lobby. It plays as an overworld and keeps its chunks in its own store;
// players in it are saved with its ID, so they come back to it. Helix's own feature,
// beyond BDS: the client sees it as the overworld, and moving between it and the
// overworld sends no ChangeDimension.
type Dimension struct {
	// ID is the DimensionId players in it are saved with. It must not be 0, 1 or 2, nor
	// another Dimension's.
	ID mcdb.Dimension
	// Open makes its store and the generator of the chunks the store does not have, once
	// the registry is frozen, as the world opens. A nil generator leaves them empty. The
	// server closes the store when it stops, or when the world fails to open.
	Open func(reg *registry.Registry) (mcdb.WorldStore, world.Generator, error)
	// MobSpawning lets mobs spawn there on their own, where Config.MobSpawning allows it.
	MobSpawning bool
}

// openDimensions opens Config.Dimensions on the overworld's settings.
func (s *Server) openDimensions(conf world.Config) (err error) {
	s.extra = make(map[mcdb.Dimension]*world.Dimension, len(s.conf.Dimensions))
	defer func() {
		if err != nil {
			err = errors.Join(err, s.closeDimensions())
		}
	}()
	for _, e := range s.conf.Dimensions {
		if e.ID == mcdb.Overworld || e.ID == mcdb.Nether || e.ID == mcdb.End || s.extra[e.ID] != nil || e.Open == nil {
			return fmt.Errorf("helix: dimension %d: needs an unused ID other than 0, 1 and 2, and Open", e.ID)
		}
		st, gen, err := e.Open(s.reg)
		if err != nil {
			return fmt.Errorf("helix: dimension %d: %w", e.ID, err)
		}
		s.extraStores = append(s.extraStores, st)
		if gen == nil {
			gen = world.Empty{}
		}
		conf.Store, conf.Generator, conf.Spawner = st, gen, nil
		if e.MobSpawning {
			conf.Spawner = mobSpawner{s}
		}
		conf.Log = s.log.With("part", "world", "dimension", int32(e.ID))
		d, err := world.New(conf)
		if err != nil {
			return fmt.Errorf("helix: dimension %d: %w", e.ID, err)
		}
		s.extra[e.ID] = d
		s.extraOrder = append(s.extraOrder, d)
	}
	return nil
}

// dimensions are the open dimensions: the overworld, the Nether, the End and
// Config.Dimensions in their order.
func (s *Server) dimensions() []*world.Dimension {
	out := make([]*world.Dimension, 0, 3+len(s.extraOrder))
	for _, d := range []*world.Dimension{s.overworld, s.nether, s.end} {
		if d != nil {
			out = append(out, d)
		}
	}
	return append(out, s.extraOrder...)
}

// closeDimensions closes Config.Dimensions and their stores, when the world fails to open.
func (s *Server) closeDimensions() error {
	errs := make([]error, 0, len(s.extraOrder)+1)
	for _, d := range s.extraOrder {
		errs = append(errs, d.Close())
	}
	s.extra, s.extraOrder = nil, nil
	return errors.Join(append(errs, s.closeDimensionStores())...)
}

// closeDimensionStores closes the stores Config.Dimensions opened.
func (s *Server) closeDimensionStores() error {
	var errs []error
	for _, st := range s.extraStores {
		if c, ok := st.(interface{ Close() error }); ok {
			errs = append(errs, c.Close())
		}
	}
	s.extraStores = nil
	return errors.Join(errs...)
}

// Dimension is the open dimension with the DimensionId id: 0, 1 and 2 for the vanilla
// ones, or a Config.Dimensions ID. Nil if it is not open. Valid once the world is open.
func (s *Server) Dimension(id mcdb.Dimension) *world.Dimension {
	switch id {
	case mcdb.Overworld:
		return s.overworld
	case mcdb.Nether:
		return s.nether
	case mcdb.End:
		return s.end
	}
	return s.extra[id]
}
