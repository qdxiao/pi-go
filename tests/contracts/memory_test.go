package contracts_test

import (
	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
	"github.com/qdxiao/pi-go/tests/contracts"
	"testing"
)

func factory(t *testing.T) pi.StateStore { t.Helper(); return memory.New() }
func TestMemoryContract(t *testing.T)    { contracts.State(t, factory) }
func TestMemoryAdmin(t *testing.T)       { contracts.Administrative(t, factory) }

func TestMemorySessions(t *testing.T) { contracts.Sessions(t, factory) }

func TestMemorySessionControl(t *testing.T) { contracts.SessionControl(t, factory) }

func TestMemoryContexts(t *testing.T) { contracts.Contexts(t, factory) }
