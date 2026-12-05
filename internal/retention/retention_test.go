package retention

import (
	"slices"
	"testing"
)

// deployments: Live image named wrongly in the database
func TestRemovableKeepsWhatContainersUseAndOnlyRemovesAppImages(t *testing.T) {
	stored := []string{
		"localhost/tero/api:deploy-1",
		"localhost/tero/api:deploy-2",
		"localhost/tero/api:deploy-3",
		"localhost/tero/buildkit:latest",
		"docker.io/moby/buildkit:v0.20.0",
		"<none>:<none>",
	}
	kept := map[string]bool{"localhost/tero/api:deploy-3": true}
	inUse := map[string]bool{"localhost/tero/api:deploy-1": true}

	got := removable(stored, kept, inUse)
	if want := []string{"localhost/tero/api:deploy-2"}; !slices.Equal(got, want) {
		t.Errorf("removable = %v, want %v", got, want)
	}
}
