package client

import (
	"context"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	ctrl "sigs.k8s.io/controller-runtime"

	keycloakApiAlpha "github.com/edenlabllc/keycloak-config-sync.operators.infra/api/v1alpha1"
	"github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/client/keycloak"
)

type recordingHandler struct {
	served []string
}

func (h *recordingHandler) Serve(_ context.Context, keycloakClient *DataClient, _ string) error {
	h.served = append(h.served, keycloakClient.Client.ClientId)

	return nil
}

func (h *recordingHandler) WithKeycloakApiClient(keycloak.Client) {}

func TestChain_Serve_SkipsRealmManagementClient(t *testing.T) {
	h := &recordingHandler{}
	c := &Chain{}
	c.Use(h)

	cl := &keycloakApiAlpha.KeycloakClient{
		Spec: keycloakApiAlpha.KeycloakClientSpec{
			Client: []keycloakApiAlpha.Client{
				{ClientId: RealmManagementClient, Name: RealmManagementClient},
				{ClientId: "app", Name: "app"},
			},
		},
	}

	err := c.Serve(ctrl.LoggerInto(context.Background(), logr.Discard()), cl, "realm")

	require.NoError(t, err)
	require.Equal(t, []string{"app"}, h.served)
	require.NotContains(t, cl.Status.ClientIDs, RealmManagementClient)
}
