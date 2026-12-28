package open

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
func (s *World) openDimensions(conf world.Config) (err error) {
	s.Extra = make(map[mcdb.Dimension]*world.Dimension, len(s.conf.Dimensions))
	defer func() {
		if err != nil {
			err = errors.Join(err, s.closeDimensions())
		}
	}()
	for _, e := range s.conf.Dimensions {
		if e.ID == mcdb.Overworld || e.ID == mcdb.Nether || e.ID == mcdb.End || s.Extra[e.ID] != nil || e.Open == nil {
			return fmt.Errorf("helix: dimension %d: needs an unused ID other than 0, 1 and 2, and Open", e.ID)
		}
		st, gen, err := e.Open(s.conf.Registry)
		if err != nil {
			return fmt.Errorf("helix: dimension %d: %w", e.ID, err)
		}
		s.extraStores = append(s.extraStores, st)
		if gen == nil {
			gen = world.Empty{}
		}
		conf.Dim, conf.Store, conf.Generator, conf.Spawner = mcdb.Overworld, st, gen, nil
		if e.MobSpawning {
			conf.Spawner = mobSpawner{s}
		}
		conf.Log = s.conf.Log.With("part", "world", "dimension", int32(e.ID))
		d, err := world.New(conf)
		if err != nil {
			return fmt.Errorf("helix: dimension %d: %w", e.ID, err)
		}
		s.Extra[e.ID] = d
		s.extraOrder = append(s.extraOrder, d)
	}
	return nil
}

// closeDimensions closes Config.Dimensions and their stores, when the world fails to open.
func (s *World) closeDimensions() error {
	errs := make([]error, 0, len(s.extraOrder)+1)
	for _, d := range s.extraOrder {
		errs = append(errs, d.Close())
	}
	s.Extra, s.extraOrder = nil, nil
	return errors.Join(append(errs, s.closeDimensionStores())...)
}

// closeDimensionStores closes the stores Config.Dimensions opened.
func (s *World) closeDimensionStores() error {
	var errs []error
	for _, st := range s.extraStores {
		if c, ok := st.(interface{ Close() error }); ok {
			errs = append(errs, c.Close())
		}
	}
	s.extraStores = nil
	return errors.Join(errs...)
}
