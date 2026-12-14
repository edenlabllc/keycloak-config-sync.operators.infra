# Keycloak 23.0.4 → 26.8.2 migration: conclusion

Status: code changes done and verified end to end, **not committed yet**.
Details of every code change and the cases it covers: [keycloak-26-code-changes.md](keycloak-26-code-changes.md).

## Scope

- Goal: the operator keeps its current behaviour on Keycloak 26.8.2. No new features.
- Real use cases: the two values files in `_external_src/crd-helm-values-examples`
  (`kodjin-analytics-keycloak-config-sync`, `fhir-server-keycloak-config`),
  rendered by the chart `_external_src/operator-crd-helm-chart/keycloak-config`.
- Out of scope:
  - alignment with upstream edp-keycloak-operator 1.36 (planned as a separate iteration);
  - the merged v1alpha1 CRDs, which are an intentional divergence from upstream;
  - migrating existing realm data: realms are created from scratch by the operator;
  - Dynamic Client Registration, which is not used.

## Verification

Final run from scratch:

- **Environment:**
  - stock Keycloak 26.8.2 (`start-dev`) and a fresh minikube;
  - CRDs from `config/crd/bases`;
  - the operator run locally with `go run`.
- **Applied configs:** both configs at once with `kubectl apply --server-side`. The fhir config needs two adaptations, because its custom Keycloak plugins are not in the stock image:
  - custom protocol mappers replaced by `oidc-usersessionmodel-note-mapper`;
  - custom authenticators replaced by `auth-cookie` / `auth-otp-form`.
- **Results**, without an operator restart:
  - all CRs `Completed`, including all 83 scope mappings;
  - no client registration policy with an empty subType;
  - anonymous client registration rejected with `403` in both realms (`201` before the fix);
  - user `amy` keeps the `resourceId` attribute;
  - the SMART Login executions are in the configured order.
- The unit test suite passes: `go test ./...`.
- Fix 7 was made after this run. It was verified separately on the same environment with test mappings: retry until the `FromClient` exists, and deletion after the `FromClient` is gone from Keycloak. The `adminUrl` documentation update has no runtime effect.

Run of the fhir config with the custom plugins, from scratch:

- **Environment:**
  - the custom Keycloak 26.8.2 image (`keycloak.fhir`, built from its `Dockerfile`, `start-dev`). It provides the custom providers the config uses: `audience-validator`, `auth-select-patient`, `oidc-client-scopes-selection-usersessionmodel-note-mapper`, `oidc-patient-prefix-usersessionmodel-note-mapper`;
  - a fresh minikube and the operator with all fixes, as above.
- **Applied config:** the latest fhir config without plugin substitutions. Changes: `userProfileConfig.unmanagedAttributePolicy: ADMIN_EDIT` (required, see 2.1) and the Helm label `host` replaced by a test host.
- **Results**, without an operator restart:
  - all CRs `Completed`. The errors in the operator log are the expected ordering ones on a fresh install: realm not created yet, `amy` saved before the realm user profile (fix 3 retried it), the browser flow set before the auth flow existed;
  - Keycloak has the 451 `oidc-client-scopes-selection-usersessionmodel-note-mapper` and the 1 `oidc-patient-prefix-usersessionmodel-note-mapper` mappers of the config;
  - the realm browser flow is `SMART App Launch`, and its `SMART Login` executions are in the configured order: `audience-validator` (disabled), `auth-username-password-form`, `auth-select-patient`;
  - user `amy` keeps the `resourceId` attribute; anonymous client registration is rejected with `403`.
- **SMART login** as `amy` through `infernoPublic` (scopes `openid fhirUser patient/Patient.read`):
  - `auth-select-patient` selected amy's only patient without a form: the token response has `patient` and the access token `patient_id`;
  - the id token has `fhirUser: Patient/<id>` from the patient-prefix mapper;
  - the access token `aud` is the configured FHIR audience;
  - the client-scopes-selection mapper ran (Keycloak log). It does not change `scope`, because the `CLIENT_SCOPES_SELECTION` required action is not enabled by the config;
  - Keycloak showed the "update profile" page before issuing the code, see 2.3.
- **Not verified:** a user with several patients. That path calls the FHIR server and needs an `internalFhirUrl` authenticator config, see 3.7.

---

## 1. What we fixed and why

| # | Change | Why | Keycloak-version related |
|---|--------|-----|--------------------------|
| 1 | Removed the fallback "`adminUrl` = `webUrl` when empty", and the field documentation (Go type, CRD, sample) that described it | Keycloak 26 rejects a client whose admin URL is the `${authBaseUrl}` placeholder. The kodjin `analytics-builder` client got it through this fallback. | yes |
| 2 | The built-in `realm-management` client is skipped | Keycloak 26 forbids changes to `realm-management` and its roles (HTTP 403). The whole KeycloakClient CR failed because of it. | yes |
| 3 | KeycloakUser verifies that the attributes were saved, and retries if not | Keycloak 24+ silently drops user attributes that the realm user profile does not allow. Users created before the realm user profile step lost them (fhir `amy` / `resourceId`). | yes |
| 4 | KeycloakScopeMapping retries when a role / client scope does not exist yet | Previously the CR was marked `Completed` with an error and never retried, so the kodjin scope mappings needed an operator restart. | no (pre-existing) |
| 5 | No nil-pointer panic when the client scope of a scope mapping is missing | Sync and delete dereferenced a missing client scope and crashed the reconcile. | no (pre-existing) |
| 6 | KeycloakComponent sends `subType` and matches components by name **and** subType | The operator overwrote Keycloak's default anonymous client registration policies (Trusted Hosts, Consent Required, Max Clients, …) with `subType: ""`, which deactivated them. **Anonymous client registration was open in every managed realm**, most likely in the current Keycloak 23 environments too. | no (pre-existing, security) |
| 7 | KeycloakScopeMapping: fixed the typo `not fount` → `not found` in the "missing `FromClient` / client scope" messages | The typo made these errors bypass fix 4: they were retried with exponential backoff, and a mapping whose `FromClient` / client scope was already gone from Keycloak could not be deleted (stuck in `Terminating`). | no (pre-existing) |

## 2. Required values changes

1. **Realm user profile: allow the user attributes the configs set.**
   - Keycloak 24+ always has the declarative user profile on, and by default it drops attributes that are not declared in it.
   - fhir sets `resourceId` on user `amy`. Add to the fhir realm:
     ```yaml
     realm:
       realms:
         fhir:
           userProfileConfig:
             unmanagedAttributePolicy: ADMIN_EDIT
     ```
   - Alternative: declare each attribute (e.g. `resourceId`) in `userProfileConfig.attributes`.
   - Applies to every realm whose users have attributes.
2. **`adminUrl` must be set explicitly where a client needs it.**
   - The operator no longer copies `webUrl` into an empty `adminUrl`.
   - Only clients that rely on the admin URL need it, e.g. for back-channel logout or admin callbacks.
   - In the current configs only kodjin `analytics-builder` relied on the fallback, and its value was the invalid `${authBaseUrl}`.
3. **Decide how to handle the "update profile" page on login.**
   - Keycloak 24+ realms have a user profile that by default requires `email`, `firstName` and `lastName`. A user who lacks any of them is sent to the "update profile" page (required action `VERIFY_PROFILE`) on login. On Keycloak 23 this check was off by default.
   - fhir `amy` has all three empty and gets the page; so does any other user without them, including Inferno test runs.
   - Options:
     - set `email`, `firstName` and `lastName` on the users in the config. Covers only the users the config manages;
     - make the attributes optional: list `email`, `firstName`, `lastName` under `userProfileConfig.attributes` without `required`. The operator replaces an attribute definition with the same name entirely, so each must be written in full (validations and permissions copied from the Keycloak 26 defaults). Covers all users.
   - The operator cannot disable the `VERIFY_PROFILE` required action: the realm CR has no required actions setting.

## 3. Optional / recommended values changes

1. **Remove the client registration policy components that copy Keycloak defaults.** They are identical to Keycloak's defaults and were copied from a realm export:
   - kodjin: `Trusted Hosts`, `Consent Required`, `Max Clients Limit`, `Full Scope Disabled`, `Allowed Client Scopes`, `Allowed Protocol Mapper Types`, `Auth Allowed Client Scopes`, `Auth Allowed Protocol Mapper Types`;
   - fhir: the same entries, with `… authenticated` names for the authenticated ones.

   With fix 6 they are harmless: the anonymous ones update the defaults in place, and the authenticated ones become identical duplicates. But they pin Keycloak 23 defaults.

   **Caveat for existing realms** that were already broken by the subType bug (current Keycloak 23 environments):
   1. Deploy the fixed operator with the config unchanged first. This recreates the active anonymous policies.
   2. Verify that anonymous registration returns `403`.
   3. Only then remove the entries.
   4. The leftover components with an empty subType are inert and can be deleted by hand.
2. **Remove `openid` / `launch/patient` from one of the two lists** on `inferno`, `infernoGSS`, `infernoPublic`, `jungle`. They are listed as both default and optional, and Keycloak keeps a scope only as one of them.
3. **Remove `role_list` from OIDC clients.** It is a SAML scope and Keycloak does not attach it to OIDC clients.
4. **Remove the duplicated `user/*.rs` entry** in the fhir allowed client scopes.
5. **Remove leftovers that no longer have an effect:**
   - `webUrl: ${authBaseUrl}`;
   - empty `adminUrl: ""`;
   - the `realm-management` client entries, which are ignored now (fix 2).
6. **Pending: full review of the values against the Keycloak 23 and 26 defaults** (realm settings, key providers, built-in clients and scopes, flows, required actions). Planned after this iteration:
   - classify every setting as "identical to the Keycloak 26 default → remove", "Keycloak 23 default that differs in 26 → consider" or "intentional → keep";
   - check specifically the new `basic` scope (it carries the `sub` claim) on clients whose default scopes were copied from Keycloak 23;
   - check the key providers: the configs use `hmac-generated` HS256, while Keycloak 26 creates `hmac-generated-hs512`.
7. **Check the `auth-select-patient` configuration** (not related to the Keycloak version). The fhir `SMART Login` execution has no authenticator config. The plugin needs `internalFhirUrl` in it for users with several patients, otherwise their login fails ("The Patient Selection Authenticator must be configured with a valid FHIR base URL"). Users with one patient, like `amy`, are not affected. The KeycloakAuthFlow CR supports `authenticatorConfig` on an execution.

## 4. Required chart changes

None identified. The chart renders valid CRs for Keycloak 26 with the values changes above.

## 5. Optional / recommended chart changes

1. **Fix the `adminUrl` comment in the chart `values.yaml`.** It still says "If empty, webUrl is used", which is no longer true after fix 1. Remove that line. The same text in the operator (Go type, CRD description, sample) is already fixed.
2. **Keep the admin credentials Secret when the CRs are deleted.** For example, use `helm.sh/resource-policy: keep` on the chart-managed admin Secret, or reference a pre-existing Secret (`keycloakCluster.secretRef`). Otherwise the finalizers deadlock (see 6.1).
3. **Document `kubectl apply --server-side` for manual applies.** The rendered fhir KeycloakClient CR (all fhir clients and scopes in one object) is larger than the 256 KB annotation limit of client-side `kubectl apply`. Helm installs are not affected by this limit.

## 6. Bugs unrelated to the Keycloak version (future tasks)

1. **Deleting the CRs together with the admin Secret deadlocks the finalizers.**
   - Trigger: `kubectl delete -f` of the whole render; probably also `helm uninstall` (not verified).
   - The finalizers cannot log in to Keycloak (`secret not found`), so the CRs hang.
2. **`syncClientScopeProtocolMappers` deletes and recreates all protocol mappers of a client scope on every reconcile.**
   - The mapper IDs churn.
   - There is a short window in which tokens miss claims.
3. **`addScopeToClient` logs and swallows errors when linking a scope to a client.** A failed link is visible only in the operator log, not in the CR status.
4. **The operator saves whole CRs with `Update`** to add labels (realm) and finalizers (auth flow).
   - `kubectl apply --server-side` then reports conflicts with the operator as a field manager on `KeycloakRealm.spec.roles` and `KeycloakAuthFlow.spec.authenticationExecutions`. This suggests that the operator changes spec content in memory.
   - It may affect server-side-apply deployments (Helm 4, GitOps). Needs investigation.
5. **`KeycloakScopeMapping.SetError` always clears the error** (`api/v1alpha1/keycloakscopemapping_types.go`). It sets the message and then unconditionally overwrites it with `""`. It is harmless today because the controller sets `Status.Error` directly.
6. **Dead code reported by the linter:**
   - the constant `realmUsersProfile` (`gocloak_adapter.go`);
   - the function `convertMapRoleToRoleValues` (`gocloak_adapter_scope_mapping.go`).

## 7. What does not work after the migration

1. **The `realm-management` client and its roles cannot be configured.** Keycloak 26 forbids any modification, and the operator ignores its spec (fix 2).
2. **Empty-string client scope attributes are not stored.** Keycloak 26 drops attributes with value `""`, so they never appear in Keycloak. The scope behaves as if the attribute were not set.
3. **`adminUrl` is no longer derived from `webUrl`.** This is a behaviour change: clients that need an admin URL must set it explicitly (see 2.2).
4. **Unmanaged user attributes are dropped unless the realm user profile allows them.** This is a Keycloak 24+ behaviour; see 2.1. With fix 3 the operator reports it as an error instead of silently losing data.
5. **New built-in client scopes appear in every new realm** and are not part of the configs: `basic`, `organization`, `service_account`, `kc-admin-api`, `saml_organization`, `AuthnContextClassRef`. This is expected. Their effect on tokens (`basic` → `sub`) is part of the pending defaults review (3.6).
6. **Users without `email`, `firstName` or `lastName` get the "update profile" page on login.** This is a Keycloak 24+ default; see 2.3 for the options.
