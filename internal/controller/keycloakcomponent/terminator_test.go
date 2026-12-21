package keycloakcomponent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/client/keycloak/adapter"
	"github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/client/keycloak/mocks"
)

func TestTerminator_DeleteResource(t *testing.T) {
	tests := []struct {
		name       string
		existing   []adapter.Component
		wantDelete string // ID of the deleted component, empty if nothing must be deleted
	}{
		{
			name: "deletes the component with the same name and subType",
			existing: []adapter.Component{
				{ID: "auth-id", Name: "Allowed Client Scopes", SubType: "authenticated"},
				{ID: "anon-id", Name: "Allowed Client Scopes", SubType: "anonymous"},
			},
			wantDelete: "anon-id",
		},
		{
			name: "skips when only the same name with another subType exists",
			existing: []adapter.Component{
				{ID: "auth-id", Name: "Allowed Client Scopes", SubType: "authenticated"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kClient := mocks.NewMockClient(t)
			kClient.EXPECT().GetComponents(mock.Anything, "realm", mock.Anything).Return(tt.existing, nil)

			if tt.wantDelete != "" {
				kClient.EXPECT().DeleteComponent(mock.Anything, "realm", tt.wantDelete).Return(nil)
			}

			term := makeTerminator("realm", "Allowed Client Scopes", "anonymous", kClient, false)

			require.NoError(t, term.DeleteResource(context.Background()))
		})
	}
}
