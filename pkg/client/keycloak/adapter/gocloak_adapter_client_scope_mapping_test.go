package adapter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGoCloakAdapter_ClientScopeMapping_ClientScopeNotFound(t *testing.T) {
	// Keycloak returns no client scopes, so the referenced one does not exist (yet).
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setJSONContentType(w)
		_, _ = w.Write([]byte("[]"))
	}))
	defer server.Close()

	opts := ScopeMappingOptions{ClientScope: "missing-scope"}
	roles := []RealmRole{{Name: "role1"}}

	t.Run("sync", func(t *testing.T) {
		a := initClientScopeAdapter(t, server)

		err := a.SyncRealmClientScopeMapping(context.Background(), "from-client-id", "realm1", roles, opts)
		require.Error(t, err)
		require.True(t, IsErrNotFound(err))
	})

	t.Run("delete", func(t *testing.T) {
		a := initClientScopeAdapter(t, server)

		err := a.DeleteClientScopeMappingRealmRoles(context.Background(), "realm1", "from-client-id", opts, roles)
		require.Error(t, err)
		require.True(t, IsErrNotFound(err))
	})
}
