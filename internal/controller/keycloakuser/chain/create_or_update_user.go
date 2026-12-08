package chain

import (
	"context"
	"fmt"
	"slices"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	keycloakApiAlpha "github.com/edenlabllc/keycloak-config-sync.operators.infra/api/v1alpha1"
	keycloakv2 "github.com/edenlabllc/keycloak-config-sync.operators.infra/pkg/client/keycloakv2"
)

const updatePasswordAction = "UPDATE_PASSWORD"

type CreateOrUpdateUser struct {
	k8sClient client.Client
	kClientV2 *keycloakv2.KeycloakClient
}

func NewCreateOrUpdateUser(k8sClient client.Client, kClientV2 *keycloakv2.KeycloakClient) *CreateOrUpdateUser {
	return &CreateOrUpdateUser{k8sClient: k8sClient, kClientV2: kClientV2}
}

func (h *CreateOrUpdateUser) WithKeycloakApiClient(kClientV2 *keycloakv2.KeycloakClient) {
	h.kClientV2 = kClientV2
}

func (h *CreateOrUpdateUser) Serve(
	ctx context.Context,
	user *keycloakApiAlpha.KeycloakUser,
	realmName string,
	userCtx *UserContext,
) error {
	log := ctrl.LoggerFrom(ctx)
	log.Info("Creating or updating user in Keycloak")

	userSpec := user.Spec.DeepCopy()
	addOnly := user.IsReconciliationStrategyAddOnly()

	existing, _, err := h.kClientV2.Users.FindUserByUsername(ctx, realmName, userSpec.Username)
	if err != nil && !keycloakv2.IsNotFound(err) {
		return fmt.Errorf("unable to find user by username: %w", err)
	}

	if keycloakv2.IsNotFound(err) {
		// User does not exist — create
		newUser := keycloakv2.UserRepresentation{
			Username:        &userSpec.Username,
			Enabled:         &userSpec.Enabled,
			EmailVerified:   &userSpec.EmailVerified,
			FirstName:       &userSpec.FirstName,
			LastName:        &userSpec.LastName,
			RequiredActions: &userSpec.RequiredUserActions,
			Email:           &userSpec.Email,
		}

		if len(userSpec.AttributesV2) > 0 {
			newUser.Attributes = makeUserAttributes(nil, userSpec.AttributesV2, addOnly)
		}

		resp, err := h.kClientV2.Users.CreateUser(ctx, realmName, newUser)
		if err != nil {
			return fmt.Errorf("unable to create user: %w", err)
		}

		userID := keycloakv2.GetResourceIDFromResponse(resp)
		if userID == "" {
			return fmt.Errorf("unable to get user ID from response")
		}

		userCtx.UserID = userID

		log.Info("User created successfully", "userID", userID)

		return h.verifyAttributes(ctx, realmName, userSpec)
	}

	// User exists — update
	requiredActions := preserveUpdatePasswordAction(existing.RequiredActions, userSpec.RequiredUserActions)
	existing.Username = &userSpec.Username
	existing.Enabled = &userSpec.Enabled
	existing.EmailVerified = &userSpec.EmailVerified
	existing.FirstName = &userSpec.FirstName
	existing.LastName = &userSpec.LastName
	existing.RequiredActions = &requiredActions
	existing.Email = &userSpec.Email

	if len(userSpec.AttributesV2) > 0 {
		existing.Attributes = makeUserAttributes(existing.Attributes, userSpec.AttributesV2, addOnly)
	}

	if _, err := h.kClientV2.Users.UpdateUser(ctx, realmName, *existing.Id, *existing); err != nil {
		return fmt.Errorf("unable to update user: %w", err)
	}

	userCtx.UserID = *existing.Id

	log.Info("User updated successfully", "userID", *existing.Id)

	return h.verifyAttributes(ctx, realmName, userSpec)
}

// verifyAttributes reads the user back and fails if Keycloak did not store some of the spec attributes.
// Keycloak 24+ silently drops attributes not allowed by the realm user profile, e.g. when the user is
// created before the realm userProfileConfig is applied. The error makes the reconcile retry.
func (h *CreateOrUpdateUser) verifyAttributes(
	ctx context.Context,
	realmName string,
	userSpec *keycloakApiAlpha.KeycloakUserSpec,
) error {
	if len(userSpec.AttributesV2) == 0 {
		return nil
	}

	saved, _, err := h.kClientV2.Users.FindUserByUsername(ctx, realmName, userSpec.Username)
	if err != nil {
		return fmt.Errorf("unable to read back user: %w", err)
	}

	var missing []string

	for k, v := range userSpec.AttributesV2 {
		if len(v) > 0 && (saved.Attributes == nil || len((*saved.Attributes)[k]) == 0) {
			missing = append(missing, k)
		}
	}

	if len(missing) > 0 {
		slices.Sort(missing)

		return fmt.Errorf("user attributes %v were not saved by Keycloak, "+
			"check realm userProfileConfig (unmanagedAttributePolicy or attributes)", missing)
	}

	return nil
}

// makeUserAttributes merges desired attributes into existing ones respecting addOnly semantics.
func makeUserAttributes(existing *map[string][]string, desired map[string][]string, addOnly bool) *map[string][]string {
	attrs := make(map[string][]string)

	if existing != nil {
		for k, v := range *existing {
			attrs[k] = v
		}
	}

	for k, v := range desired {
		if addOnly {
			current := attrs[k]

			for _, newVal := range v {
				if !slices.Contains(current, newVal) {
					current = append(current, newVal)
				}
			}

			attrs[k] = current
		} else {
			attrs[k] = v
		}
	}

	if !addOnly {
		for k := range attrs {
			if _, exists := desired[k]; !exists {
				delete(attrs, k)
			}
		}
	}

	return &attrs
}

// preserveUpdatePasswordAction merges required actions, preserving UPDATE_PASSWORD
// if it was already present in Keycloak.
func preserveUpdatePasswordAction(current *[]string, desired []string) []string {
	result := slices.Clone(desired)

	if current != nil && slices.Contains(*current, updatePasswordAction) && !slices.Contains(result, updatePasswordAction) {
		result = append(result, updatePasswordAction)
	}

	return result
}
