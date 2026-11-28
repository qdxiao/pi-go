package tools_test

import (
	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
	"github.com/qdxiao/pi-go/tests/contracts"
	"testing"
)

func TestMemoryToolResultContract(t *testing.T) {
	contracts.ToolResults(t, func(*testing.T) pi.StateStore { return memory.New() })
}

func TestMemoryEnterpriseContract(t *testing.T) {
	contracts.Enterprise(t, func(*testing.T) pi.StateStore { return memory.New() })
}
