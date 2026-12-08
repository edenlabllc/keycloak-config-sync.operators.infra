package keycloakcomponent

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/Nerzal/gocloak/v12"
	"github.com/edenlabllc/keycloak-config-sync.operators.infra/api/common"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	keycloakApiAlpha "github.com/edenlabllc/keycloak-config-sync.operators.infra/api/v1alpha1"
	"github.com/edenlabllc/keycloak-config-sync.operators.infra/internal/controller/helper"
	"github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/client/keycloak"
	"github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/client/keycloak/adapter"
	"github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/objectmeta"
)

const finalizerName = "keycloak.realmcomponent.operator.finalizer.name"

type Helper interface {
	SetFailureCount(fc helper.FailureCountable) time.Duration
	TryToDelete(ctx context.Context, obj client.Object, terminator helper.Terminator, finalizer string) (isDeleted bool, resultErr error)
	SetRealmOwnerRef(ctx context.Context, object helper.ObjectWithRealmRef) error
	GetKeycloakRealmFromRef(ctx context.Context, object helper.ObjectWithRealmRef, kcClient keycloak.Client) (*gocloak.RealmRepresentation, error)
	CreateKeycloakClientFromConfigRef(ctx context.Context, object helper.ObjectWithConfigRef) (keycloak.Client, error)
}

type RefClient interface {
	MapComponentConfigSecretsRefs(ctx context.Context, config map[string][]string, namespace string) error
}

type Reconcile struct {
	client                  client.Client
	helper                  Helper
	secretRefClient         RefClient
	successReconcileTimeout time.Duration
	scheme                  *runtime.Scheme
}

func NewReconcile(k8sClient client.Client, scheme *runtime.Scheme, controllerHelper Helper, secretRefClient RefClient) *Reconcile {
	return &Reconcile{
		client:          k8sClient,
		scheme:          scheme,
		helper:          controllerHelper,
		secretRefClient: secretRefClient,
	}
}

func (r *Reconcile) SetupWithManager(mgr ctrl.Manager, successReconcileTimeout time.Duration) error {
	r.successReconcileTimeout = successReconcileTimeout

	pred := predicate.Funcs{
		UpdateFunc: isSpecUpdated,
	}

	err := ctrl.NewControllerManagedBy(mgr).
		For(&keycloakApiAlpha.KeycloakComponent{}, builder.WithPredicates(pred)).
		Complete(r)
	if err != nil {
		return fmt.Errorf("failed to setup keycloakRealmComponent controller: %w", err)
	}

	return nil
}

func isSpecUpdated(e event.UpdateEvent) bool {
	oo, ok := e.ObjectOld.(*keycloakApiAlpha.KeycloakComponent)
	if !ok {
		return false
	}

	no, ok := e.ObjectNew.(*keycloakApiAlpha.KeycloakComponent)
	if !ok {
		return false
	}

	return !reflect.DeepEqual(oo.Spec, no.Spec) ||
		(oo.GetDeletionTimestamp().IsZero() && !no.GetDeletionTimestamp().IsZero())
}

// +kubebuilder:rbac:groups=config.idp.edenlab.io,namespace=keycloak,resources=keycloakcomponents,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=config.idp.edenlab.io,namespace=keycloak,resources=keycloakcomponents/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=config.idp.edenlab.io,namespace=keycloak,resources=keycloakcomponents/finalizers,verbs=update

// Reconcile is a loop for reconciling KeycloakRealmComponent object.
// nolint:cyclop
// nolint:funlen
func (r *Reconcile) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	log := ctrl.LoggerFrom(ctx)
	log.Info("Reconciling KeycloakRealmComponent")

	keycloakRealmComponent := &keycloakApiAlpha.KeycloakComponent{}
	if err := r.client.Get(ctx, request.NamespacedName, keycloakRealmComponent); err != nil {
		if k8sErrors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}

		return ctrl.Result{}, fmt.Errorf("unable to get KeycloakRealmComponent: %w", err)
	}

	err := r.helper.SetRealmOwnerRef(ctx, keycloakRealmComponent)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("unable to get realm owner ref: %w", err)
	}

	if err = r.setComponentOwnerReference(ctx, keycloakRealmComponent); err != nil {
		return reconcile.Result{}, err
	}

	kClient, err := r.helper.CreateKeycloakClientFromConfigRef(ctx, keycloakRealmComponent)
	if err != nil {
		if errors.Is(err, helper.ErrKeycloakIsNotAvailable) {
			return ctrl.Result{
				RequeueAfter: helper.RequeueOnKeycloakNotAvailablePeriod,
			}, nil
		}

		return ctrl.Result{}, fmt.Errorf("unable to create keycloak client: %w", err)
	}

	realm, err := r.helper.GetKeycloakRealmFromRef(ctx, keycloakRealmComponent, kClient)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("unable to get realm: %w", err)
	}

	term := makeTerminator(
		gocloak.PString(realm.Realm),
		keycloakRealmComponent.Spec.Name,
		keycloakRealmComponent.Spec.SubType,
		kClient,
		objectmeta.PreserveResourcesOnDeletion(keycloakRealmComponent),
	)

	if deleted, err := r.helper.TryToDelete(ctx, keycloakRealmComponent, term, finalizerName); err != nil {
		return ctrl.Result{}, fmt.Errorf("unable to tryToDelete realm component %w", err)
	} else if deleted {
		return reconcile.Result{}, nil
	}

	if err := r.tryReconcile(ctx, keycloakRealmComponent, gocloak.PString(realm.Realm), kClient); err != nil {
		keycloakRealmComponent.Status.Error = err.Error()
		keycloakRealmComponent.Status.Phase = common.PhaseFailed
		requeueAfter := r.helper.SetFailureCount(keycloakRealmComponent)

		if statusErr := r.client.Status().Update(ctx, keycloakRealmComponent); statusErr != nil {
			return ctrl.Result{}, fmt.Errorf("unable to update KeycloakRealmComponent status: %w", statusErr)
		}

		return ctrl.Result{
			RequeueAfter: requeueAfter,
		}, fmt.Errorf("unable to reconcile KeycloakRealmComponent: %w", err)
	}

	helper.SetSuccessStatus(keycloakRealmComponent)

	if err := r.client.Status().Update(ctx, keycloakRealmComponent); err != nil {
		return ctrl.Result{}, fmt.Errorf("unable to update KeycloakRealmComponent status: %w", err)
	}

	return reconcile.Result{}, nil
}

func (r *Reconcile) tryReconcile(
	ctx context.Context,
	keycloakRealmComponent *keycloakApiAlpha.KeycloakComponent,
	realmName string,
	kClient keycloak.Client,
) error {
	keycloakComponent, err := r.createKeycloakComponent(ctx, keycloakRealmComponent, realmName, kClient)
	if err != nil {
		return fmt.Errorf("unable to create keycloak component: %w", err)
	}

	if err = r.secretRefClient.MapComponentConfigSecretsRefs(ctx, keycloakComponent.Config, keycloakRealmComponent.Namespace); err != nil {
		return fmt.Errorf("unable to map config secrets: %w", err)
	}

	cmp, err := getComponent(ctx, kClient, realmName, keycloakComponent.Name, keycloakComponent.SubType)
	if err != nil {
		if !adapter.IsErrNotFound(err) {
			return fmt.Errorf("unable to get component, unexpected error: %w", err)
		}

		if err := kClient.CreateComponent(ctx, realmName, keycloakComponent); err != nil {
			return fmt.Errorf("unable to create component %w", err)
		}

		return nil
	}

	keycloakComponent.ID = cmp.ID

	if err := kClient.UpdateComponent(ctx, realmName, keycloakComponent); err != nil {
		return fmt.Errorf("unable to update component: %w", err)
	}

	return nil
}

// getComponent finds the realm component by name and subType. Names are not unique in Keycloak,
// e.g. the default anonymous and authenticated client registration policies share names.
func getComponent(
	ctx context.Context,
	kClient keycloak.Client,
	realmName, name, subType string,
) (*adapter.Component, error) {
	components, err := kClient.GetComponents(ctx, realmName, &adapter.GetComponentsParams{Name: &name})
	if err != nil {
		return nil, fmt.Errorf("unable to get components: %w", err)
	}

	for i := range components {
		if components[i].Name == name && components[i].SubType == subType {
			return &components[i], nil
		}
	}

	return nil, adapter.NotFoundError("component not found")
}

func (r *Reconcile) createKeycloakComponent(
	ctx context.Context,
	component *keycloakApiAlpha.KeycloakComponent,
	kcRealmName string,
	kClient keycloak.Client,
) (*adapter.Component, error) {
	ksComponent := &adapter.Component{
		Name:         component.Spec.Name,
		Config:       make(map[string][]string),
		ProviderID:   component.Spec.ProviderID,
		ProviderType: component.Spec.ProviderType,
		SubType:      component.Spec.SubType,
	}

	for k, v := range component.Spec.Config {
		ksComponent.Config[k] = make([]string, len(v))
		copy(ksComponent.Config[k], v)
	}

	parenID, err := r.getParentID(ctx, component, kcRealmName, kClient)
	if err != nil {
		return nil, fmt.Errorf("unable to get parent id: %w", err)
	}

	if parenID != "" {
		ksComponent.ParentID = parenID
	}

	return ksComponent, nil
}

func (r *Reconcile) getParentID(
	ctx context.Context,
	component *keycloakApiAlpha.KeycloakComponent,
	kcRealmName string,
	kClient keycloak.Client,
) (string, error) {
	if component.Spec.ParentRef == nil {
		return "", nil
	}

	if component.Spec.ParentRef.Kind == keycloakApiAlpha.KeycloakRealmKind {
		parentRealm := &keycloakApiAlpha.KeycloakRealm{}
		if err := r.client.Get(ctx, types.NamespacedName{Name: component.Spec.ParentRef.Name, Namespace: component.GetNamespace()}, parentRealm); err != nil {
			return "", fmt.Errorf("unable to get parent kcRealmName: %w", err)
		}

		kcParentRealm, err := kClient.GetRealm(ctx, parentRealm.Spec.RealmName)
		if err != nil {
			return "", fmt.Errorf("unable to get parent kcRealmName: %w", err)
		}

		if kcParentRealm.ID == nil || *kcParentRealm.ID == "" {
			return "", fmt.Errorf("kcRealmName id is empty")
		}

		return *kcParentRealm.ID, nil
	}

	if component.Spec.ParentRef.Kind == keycloakApiAlpha.KeycloakRealmComponentKind {
		parentComponent := &keycloakApiAlpha.KeycloakComponent{}
		if err := r.client.Get(ctx, types.NamespacedName{Name: component.Spec.ParentRef.Name, Namespace: component.GetNamespace()}, parentComponent); err != nil {
			return "", fmt.Errorf("unable to get parent component: %w", err)
		}

		kcParentComponent, err := getComponent(ctx, kClient, kcRealmName, parentComponent.Spec.Name, parentComponent.Spec.SubType)
		if err != nil {
			return "", fmt.Errorf("unable to get parent component: %w", err)
		}

		return kcParentComponent.ID, nil
	}

	return "", fmt.Errorf("parent kind %s is not supported", component.Spec.ParentRef.Kind)
}

// setComponentOwnerReference sets the owner reference for the component.
// In case the component has a parent component, we need to set owner reference to it
// to trigger the deletion of the child KeycloakRealmComponent.
// In the keycloak API side child component is automatically deleted,
// so we need to do the same with the KeycloakRealmComponent resource.
func (r *Reconcile) setComponentOwnerReference(
	ctx context.Context,
	component *keycloakApiAlpha.KeycloakComponent,
) error {
	if component.Spec.ParentRef == nil || component.Spec.ParentRef.Kind != keycloakApiAlpha.KeycloakRealmComponentKind {
		return nil
	}

	for _, ref := range component.GetOwnerReferences() {
		if ref.Kind == keycloakApiAlpha.KeycloakRealmComponentKind {
			return nil
		}
	}

	parentComponent := &keycloakApiAlpha.KeycloakComponent{}
	if err := r.client.Get(ctx, types.NamespacedName{Name: component.Spec.ParentRef.Name, Namespace: component.GetNamespace()}, parentComponent); err != nil {
		return fmt.Errorf("unable to get parent component: %w", err)
	}

	gvk, err := apiutil.GVKForObject(parentComponent, r.scheme)
	if err != nil {
		return fmt.Errorf("unable to get gvk for parent component: %w", err)
	}

	ref := metav1.OwnerReference{
		APIVersion:         gvk.GroupVersion().String(),
		Kind:               gvk.Kind,
		Name:               parentComponent.GetName(),
		UID:                parentComponent.GetUID(),
		BlockOwnerDeletion: ptr.To(true),
		Controller:         ptr.To(false),
	}
	component.SetOwnerReferences([]metav1.OwnerReference{ref})

	if err := r.client.Update(ctx, component); err != nil {
		return fmt.Errorf("failed to set owner reference %s: %w", parentComponent.Name, err)
	}

	return nil
}
