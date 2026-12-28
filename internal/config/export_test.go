package config

import "time"

// What the tests of the installer reach into.
var NewSetupCodeText = newSetupCode

// CodeAlphabet is the alphabet of the setup code.
const CodeAlphabet = codeAlphabet

// PingTimeout is how long the check of the address waits.
const PingTimeout = pingTimeout

// BeforeFinish runs f between the reading and the writing of finish.
func (s *Service) BeforeFinish(f func()) { s.beforeFinish = f }

// BeforeCreate runs f in a copy that found no row, before it inserts one.
func (s *Service) BeforeCreate(f func()) { s.beforeCreate = f }

// Pause takes the place of the wait after a failed test.
func (s *Service) Pause(f func(time.Duration)) { s.pause = f }

// Proofs is the table of the settings that ask for a recent proof.
var Proofs = proofs
