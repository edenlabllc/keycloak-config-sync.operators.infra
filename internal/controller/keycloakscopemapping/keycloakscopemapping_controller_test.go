package keycloakscopemapping

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Nerzal/gocloak/v12"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/edenlabllc/keycloak-config-sync.operators.infra/api/common"
	keycloakApiAlpha "github.com/edenlabllc/keycloak-config-sync.operators.infra/api/v1alpha1"
	"github.com/edenlabllc/keycloak-config-sync.operators.infra/internal/controller/helper"
	helpermock "github.com/edenlabllc/keycloak-config-sync.operators.infra/internal/controller/helper/mocks"
	"github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/client/keycloak/adapter"
	"github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/client/keycloak/mocks"
)

func TestReconcile_Reconcile(t *testing.T) {
	tests := []struct {
		name             string
		status           keycloakApiAlpha.KeycloakScopeMappingStatus
		getClientErr     error
		syncErr          error
		wantRequeueAfter time.Duration
		wantStatus       keycloakApiAlpha.KeycloakScopeMappingStatus
	}{
		{
			name:             "from client not found yet - failed status and requeue",
			getClientErr:     adapter.NotFoundError("client not found"),
			wantRequeueAfter: 10 * time.Second,
			wantStatus: keycloakApiAlpha.KeycloakScopeMappingStatus{
				Phase: common.PhaseFailed,
				Error: "unable to create keycloak scope mapping: not found syncClientScopeMapping FromClient from-client",
			},
		},
		{
			name:             "role not found yet - failed status and requeue",
			syncErr:          errors.New("failed to find role with name role1"),
			wantRequeueAfter: 10 * time.Second,
			wantStatus: keycloakApiAlpha.KeycloakScopeMappingStatus{
				Phase: common.PhaseFailed,
				Error: "unable to create keycloak scope mapping: failed to SyncRealmClientScopeMapping: " +
					"failed to find role with name role1",
			},
		},
		{
			name: "success after failures - completed status and failures reset",
			status: keycloakApiAlpha.KeycloakScopeMappingStatus{
				Phase:        common.PhaseFailed,
				Error:        "failed to find role with name role1",
				FailureCount: 2,
			},
			wantStatus: keycloakApiAlpha.KeycloakScopeMappingStatus{
				ID:    "from-client-id",
				Phase: common.PhaseCompleted,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, keycloakApiAlpha.AddToScheme(scheme))

			scopeMapping := &keycloakApiAlpha.KeycloakScopeMapping{
				ObjectMeta: metav1.ObjectMeta{Name: "mapping", Namespace: "ns"},
				Spec: keycloakApiAlpha.KeycloakScopeMappingSpec{
					FromClient:  "from-client",
					ClientScope: "scope",
					Roles:       []keycloakApiAlpha.RoleMapper{{Name: "role1"}},
				},
				Status: tt.status,
			}

			k8sClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(scopeMapping).
				WithStatusSubresource(scopeMapping).
				Build()

			failed := tt.getClientErr != nil || tt.syncErr != nil

			kClient := mocks.NewMockClient(t)

			if tt.getClientErr != nil {
				kClient.EXPECT().GetClient(mock.Anything, "realm", "from-client").Return(nil, tt.getClientErr)
			} else {
				kClient.EXPECT().GetClient(mock.Anything, "realm", "from-client").
					Return(&gocloak.Client{ID: gocloak.StringP("from-client-id")}, nil)
				kClient.EXPECT().SyncRealmClientScopeMapping(
					mock.Anything, "from-client-id", "realm", mock.Anything, mock.Anything,
				).Return(tt.syncErr)
			}

			h := helpermock.NewMockControllerHelper(t)
			h.EXPECT().SetRealmOwnerRef(mock.Anything, mock.Anything).Return(nil)
			h.EXPECT().CreateKeycloakClientFromConfigRef(mock.Anything, mock.Anything).Return(kClient, nil)
			h.EXPECT().GetKeycloakRealmFromRef(mock.Anything, mock.Anything, mock.Anything).
				Return(&gocloak.RealmRepresentation{Realm: gocloak.StringP("realm")}, nil)
			h.EXPECT().TryToDelete(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(false, nil)

			if failed {
				h.EXPECT().SetFailureCount(mock.Anything).
					RunAndReturn(func(fc helper.FailureCountable) time.Duration {
						fc.SetFailureCount(1)

						return 10 * time.Second
					})
			}

			r := NewReconcile(k8sClient, h)

			res, err := r.Reconcile(context.Background(), reconcile.Request{
				NamespacedName: types.NamespacedName{Name: "mapping", Namespace: "ns"},
			})
			require.NoError(t, err)
			require.Equal(t, tt.wantRequeueAfter, res.RequeueAfter)

			got := &keycloakApiAlpha.KeycloakScopeMapping{}
			require.NoError(t, k8sClient.Get(context.Background(),
				types.NamespacedName{Name: "mapping", Namespace: "ns"}, got))

			if failed {
				tt.wantStatus.FailureCount = 1
			}

			require.Equal(t, tt.wantStatus, got.Status)
		})
	}
}
