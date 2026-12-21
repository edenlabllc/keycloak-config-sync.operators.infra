package keycloakcomponent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	keycloakApiAlpha "github.com/edenlabllc/keycloak-config-sync.operators.infra/api/v1alpha1"
	"github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/client/keycloak/adapter"
	"github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/client/keycloak/mocks"
	refmocks "github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/secretref/mocks"
)

func TestReconcile_tryReconcile_MatchesComponentBySubType(t *testing.T) {
	const policyType = "org.keycloak.services.clientregistration.policy.ClientRegistrationPolicy"

	tests := []struct {
		name       string
		spec       keycloakApiAlpha.KeycloakComponentSpec
		existing   []adapter.Component
		wantUpdate string // ID of the updated component, empty if a new one must be created
	}{
		{
			name: "updates the component with the same name and subType",
			spec: keycloakApiAlpha.KeycloakComponentSpec{
				Name: "Allowed Client Scopes", ProviderID: "allowed-client-templates",
				ProviderType: policyType, SubType: "anonymous",
			},
			existing: []adapter.Component{
				{ID: "auth-id", Name: "Allowed Client Scopes", SubType: "authenticated"},
				{ID: "anon-id", Name: "Allowed Client Scopes", SubType: "anonymous"},
			},
			wantUpdate: "anon-id",
		},
		{
			name: "creates the component when only the same name with another subType exists",
			spec: keycloakApiAlpha.KeycloakComponentSpec{
				Name: "Trusted Hosts", ProviderID: "trusted-hosts",
				ProviderType: policyType, SubType: "anonymous",
			},
			existing: []adapter.Component{
				{ID: "broken-id", Name: "Trusted Hosts", SubType: ""},
			},
		},
		{
			name: "updates the component without subType",
			spec: keycloakApiAlpha.KeycloakComponentSpec{
				Name: "rsa-generated", ProviderID: "rsa-generated", ProviderType: "org.keycloak.keys.KeyProvider",
			},
			existing: []adapter.Component{
				{ID: "key-id", Name: "rsa-generated"},
			},
			wantUpdate: "key-id",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			component := &keycloakApiAlpha.KeycloakComponent{
				ObjectMeta: metav1.ObjectMeta{Name: "component", Namespace: "ns"},
				Spec:       tt.spec,
			}

			refClient := refmocks.NewMockRefClient(t)
			refClient.EXPECT().MapComponentConfigSecretsRefs(mock.Anything, mock.Anything, "ns").Return(nil)

			kClient := mocks.NewMockClient(t)
			kClient.EXPECT().GetComponents(mock.Anything, "realm", mock.MatchedBy(func(p *adapter.GetComponentsParams) bool {
				return p != nil && p.Name != nil && *p.Name == tt.spec.Name
			})).Return(tt.existing, nil)

			matchSent := mock.MatchedBy(func(c *adapter.Component) bool {
				return c.Name == tt.spec.Name && c.SubType == tt.spec.SubType && c.ID == tt.wantUpdate
			})

			if tt.wantUpdate != "" {
				kClient.EXPECT().UpdateComponent(mock.Anything, "realm", matchSent).Return(nil)
			} else {
				kClient.EXPECT().CreateComponent(mock.Anything, "realm", matchSent).Return(nil)
			}

			r := &Reconcile{secretRefClient: refClient}

			require.NoError(t, r.tryReconcile(context.Background(), component, "realm", kClient))
		})
	}
}
