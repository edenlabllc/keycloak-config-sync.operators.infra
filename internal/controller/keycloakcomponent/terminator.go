package keycloakcomponent

import (
	"context"
	"fmt"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/client/keycloak"
	"github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/client/keycloak/adapter"
)

type terminator struct {
	realmName                   string
	componentName               string
	componentSubType            string
	kClient                     keycloak.Client
	preserveResourcesOnDeletion bool
}

func makeTerminator(
	realmName, componentName, componentSubType string,
	kClient keycloak.Client,
	preserveResourcesOnDeletion bool,
) *terminator {
	return &terminator{
		realmName:                   realmName,
		componentName:               componentName,
		componentSubType:            componentSubType,
		kClient:                     kClient,
		preserveResourcesOnDeletion: preserveResourcesOnDeletion,
	}
}

func (t *terminator) DeleteResource(ctx context.Context) error {
	log := ctrl.LoggerFrom(ctx)
	if t.preserveResourcesOnDeletion {
		log.Info("PreserveResourcesOnDeletion is enabled, skipping deletion.")
		return nil
	}

	log.Info("Start deleting KeycloakComponent")

	cmp, err := getComponent(ctx, t.kClient, t.realmName, t.componentName, t.componentSubType)
	if err != nil {
		if adapter.IsErrNotFound(err) {
			log.Info("Realm component not found, skipping deletion.")

			return nil
		}

		return fmt.Errorf("unable to get realm component %w", err)
	}

	if err := t.kClient.DeleteComponent(ctx, t.realmName, cmp.ID); err != nil {
		return fmt.Errorf("unable to delete realm component %w", err)
	}

	log.Info("KeycloakComponent deletion done")

	return nil
}
