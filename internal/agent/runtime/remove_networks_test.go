package runtime

import (
	"context"
	"errors"
	"testing"
)

func TestRemoveNetworksNeedsALabel(t *testing.T) {
	if err := (&Docker{}).RemoveNetworks(context.Background(), nil); !errors.Is(err, errNoNetworkLabels) {
		t.Fatalf("an unlabelled removal would reach every environment's network: %v", err)
	}
}
