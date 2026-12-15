package httpapi

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	os.Setenv("GATEWAY_NAMESPACE", "gateway")
	os.Setenv("INTEGRATIONS_NAMESPACE", "integrations")
	os.Setenv("OPENCODE_NAMESPACE", "opencode")
	os.Setenv("DATABASE_NAMESPACE", "database")
	os.Exit(m.Run())
}
