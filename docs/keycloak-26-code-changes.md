# Keycloak 26 migration: code changes

The code changes made for the Keycloak 23.0.4 → 26.8.2 migration, and the cases each one covers.
Migration summary, values and chart recommendations: [keycloak-26-migration-conclusion.md](keycloak-26-migration-conclusion.md).

| # | Change | Area | Trigger |
|---|--------|------|---------|
| 1 | [`adminUrl` is no longer copied from `webUrl`](#1-adminurl-is-no-longer-copied-from-weburl) | KeycloakClient | Keycloak 26 |
| 2 | [Built-in `realm-management` client is skipped](#2-built-in-realm-management-client-is-skipped) | KeycloakClient | Keycloak 26 |
| 3 | [User attributes are verified after save](#3-user-attributes-are-verified-after-save) | KeycloakUser | Keycloak 24+ |
| 4 | [Scope mapping retries missing dependencies](#4-scope-mapping-retries-missing-dependencies) | KeycloakScopeMapping | pre-existing bug |
| 5 | [No panic on a missing client scope in scope mappings](#5-no-panic-on-a-missing-client-scope-in-scope-mappings) | KeycloakScopeMapping | pre-existing bug |
| 6 | [Components are matched by name and subType](#6-components-are-matched-by-name-and-subtype) | KeycloakComponent | pre-existing bug, security |
| 7 | [Missing `FromClient` / client scope is handled like a missing role](#7-missing-fromclient--client-scope-is-handled-like-a-missing-role) | KeycloakScopeMapping | pre-existing bug |

All changes are covered by unit tests. Changes 1–6 were also verified together against Keycloak 26.8.2 with both real configs applied from scratch; see the Verification section of the conclusion. Change 7 was made after that run and was verified separately against the same Keycloak with test mappings; see its section.

---

## 1. `adminUrl` is no longer copied from `webUrl`

**Files:**
- `pkg/client/keycloak/adapter/gocloak_adapter.go` (`getGclCln`)
- `api/v1alpha1/keycloakclient_types.go`, `config/crd/bases/config.idp.edenlab.io_keycloakclients.yaml`, `config/samples/config_v1alpha1_keycloakclient.yaml` (documentation only)

**Problem.**
- When a client had no `adminUrl`, the operator sent `webUrl` as the admin URL. That was a backward-compatibility rule from before the `adminUrl` field existed.
- Some configs use the placeholder `${authBaseUrl}` as `webUrl`, and Keycloak 26 rejects a client with that admin URL.

**Change.**
- The fallback is removed. An empty `adminUrl` stays empty, as in upstream edp-keycloak-operator 1.36.
- The `AdminUrl` field documentation no longer says "If empty - WebUrl will be used": in the Go type, in the CRD description and in the sample. The CRD was edited by hand to match what `make manifests` generates from the Go comment.

**Cases:**

| Spec | Before | After |
|------|--------|-------|
| `adminUrl` set | sent as is | sent as is (unchanged) |
| `adminUrl` empty, `webUrl` a real URL | admin URL = `webUrl` | admin URL empty |
| `adminUrl` empty, `webUrl: ${authBaseUrl}` | admin URL = `${authBaseUrl}` → Keycloak 26 rejects the client | admin URL empty, the client is created |

**Impact.** A client that needs an admin URL (back-channel logout, admin callbacks) must set `adminUrl` explicitly. In the current configs only kodjin `analytics-builder` relied on the fallback.

**Tests:** `TestGetGclCln_AdminURL` in `gocloak_adapter_test.go` covers the explicit URL, an empty URL with a real `webUrl`, and an empty URL with a placeholder `webUrl`.

---

## 2. Built-in `realm-management` client is skipped

**File:** `internal/controller/keycloakclient/chain/client/chain.go` (`Chain.Serve`)

**Problem.**
- Keycloak 26 forbids any modification of the built-in `realm-management` client and its roles (HTTP 403).
- The configs include it because they were copied from a realm export.
- One client entry failing made the whole KeycloakClient CR fail, so the other clients in the same CR were not reconciled.

**Change.** A client entry with `clientId: realm-management` is skipped with an info log. All other entries are processed as before.

**Cases:**

| Spec | Before (Keycloak 26) | After |
|------|----------------------|-------|
| CR contains `realm-management` | 403, CR `Failed`, later clients not processed | entry ignored, CR `Completed` |
| CR without `realm-management` | unchanged | unchanged |

**Tests:** `TestChain_Serve_SkipsRealmManagementClient` in `chain_test.go`.

---

## 3. User attributes are verified after save

**File:** `internal/controller/keycloakuser/chain/create_or_update_user.go` (`verifyAttributes`)

**Problem.**
- Keycloak 24+ always has the declarative user profile on.
- By default it **silently drops** attributes that the realm user profile does not allow. The API call succeeds and the attribute is just not stored.
- Two cases hit this:
  - the realm does not allow unmanaged attributes at all (configuration problem);
  - the realm allows them (`unmanagedAttributePolicy: ADMIN_EDIT`), but the KeycloakUser was reconciled before the realm controller applied the user profile. The user profile is the last step of the realm chain, so this is a race on every fresh install.

  In both cases the user was `Completed` without its attributes, e.g. fhir `amy` without `resourceId`, and nothing retried.

**Change.**
- After creating or updating a user that has attributes in the spec, the operator reads the user back.
- If any non-empty spec attribute is missing, the reconcile fails with an error that names the missing attributes and points to the realm `userProfileConfig`.
- The failed reconcile is retried, so the race resolves itself once the realm user profile is in place.

**Cases:**

| Situation | Before | After |
|-----------|--------|-------|
| No attributes in spec | no extra call | no extra call (unchanged) |
| Attributes allowed by the user profile | `Completed` | `Completed` (one extra read) |
| User reconciled before the realm user profile is applied | `Completed`, attributes lost forever | `Failed` with the list of attributes, retried → `Completed` with attributes |
| Realm does not allow the attributes at all | `Completed`, attributes silently lost | stays `Failed` with a clear error until the realm config is fixed |

**Tests:** `create_or_update_user_test.go` covers the existing attribute cases with the read-back, plus attributes dropped on create and on update.

**End-to-end evidence:** in the run with the custom Keycloak image, `amy` was saved before the realm user profile was applied. The operator reported the missing `resourceId` twice, retried, and the user ended `Completed` with the attribute.

---

## 4. Scope mapping retries missing dependencies

**File:** `internal/controller/keycloakscopemapping/keycloakscopemapping_controller.go` (`Reconcile`)

**Problem.**
- A KeycloakScopeMapping refers to roles and client scopes that other CRs create (KeycloakClient, KeycloakRealm). On a fresh install they often do not exist yet when the mapping is reconciled.
- When the role or client scope did not exist, the error was swallowed: the CR was set to `Completed` with the error in `status.error`. There was no requeue, and the controller ignores status-only updates.
- So the mapping stayed unapplied until the operator restarted. On the kodjin config every fresh install needed an operator restart for the scope mappings to complete.

**Change.** When a role or client scope is missing, the controller now:
- sets `phase: Failed` and keeps the error message;
- requeues with the operator's standard failure backoff (`SetFailureCount`: 10s, 20s, 30s, …).

On success, `SetSuccessStatus` sets `Completed`, clears the error and resets the failure count. This is the same pattern the KeycloakClient controller uses.

What stays as before: a missing role or client scope doesn't skip the deletion step, so a mapping whose role is already gone can still be deleted.

**Cases:**

| Situation | Before | After |
|-----------|--------|-------|
| Role / client scope exists | `Completed` | `Completed` |
| Role / client scope created later by another CR | `Completed` with error, never retried | `Failed` with error, retried until `Completed` |
| Role / client scope never created (config error) | `Completed` with error | `Failed` with error, retried with growing backoff |
| Deletion while the role is already gone | finalizer removed | finalizer removed (unchanged) |

A missing `FromClient` or client scope used to bypass this path because of a typo in its message; see change 7.

**Tests:** `keycloakscopemapping_controller_test.go` (new) covers:
- a role not found → `Failed` + requeue after 10s;
- success after earlier failures → `Completed`, with the error and failure count reset.

---

## 5. No panic on a missing client scope in scope mappings

**File:** `pkg/client/keycloak/adapter/gocloak_adapter_client_scope_mapping.go` (`createOrDeleteRoleScope`, `DeleteClientScopeMappingRealmRoles`)

**Problem.**
- When the client scope of a client-scope mapping did not exist, the "not found" error was tolerated.
- The code then dereferenced the missing scope: a nil-pointer panic on sync and on delete.

**Change.** Both functions return the "not found" error of the client scope lookup:
- **sync:** the error text contains "not found", so the controller treats it as a missing dependency: `Failed` and retried with linear backoff (change 4);
- **delete:** the terminator already treats "not found" as "nothing to delete", so deletion completes.

**Cases:**

| Situation | Before | After |
|-----------|--------|-------|
| Client scope exists | mapping synced / deleted | unchanged |
| Client scope not created yet (sync) | panic | `Failed`, retried until the scope exists |
| Client scope already gone (delete) | panic, deletion blocked | deletion skipped, finalizer removed |

**Tests:** `gocloak_adapter_client_scope_mapping_test.go` (new) covers sync and delete with a missing client scope.

---

## 6. Components are matched by name and subType

**Files:**
- `internal/controller/keycloakcomponent/keycloakrealmcomponent_controller.go` (`createKeycloakComponent`, `getComponent`, `tryReconcile`, `getParentID`)
- `internal/controller/keycloakcomponent/terminator.go`
- `pkg/client/keycloak/adapter/component.go` (`DeleteComponent`)
- `pkg/client/keycloak/keycloak_client.go`

**Problem.** Two defects together:
1. The controller never sent `spec.subType` to Keycloak.
2. It found the existing component by **name only**, taking the first match. Keycloak's default client registration policies come in pairs with the same name, one with subType `anonymous` and one with `authenticated` (e.g. "Allowed Client Scopes").

Both configs re-declare Keycloak's default anonymous policies under their default names:
- the operator found the default policy by name and updated it without a subType;
- Keycloak stored `subType: ""`, and a policy with an empty subType applies to neither anonymous nor authenticated registration.

**Result:** Trusted Hosts, Consent Required, Max Clients Limit and others were deactivated, and **anyone could register a client without authentication**. A probe returned `201` in both realms, while a fresh realm returned `403`. The operator code is the same on Keycloak 23, so current environments are most likely affected too.

Deletion had the same flaw: it removed the first component with that name, which could be the other subType.

**Change:**
- The component sent to Keycloak includes `subType` from the spec.
- A new helper `getComponent` finds the existing component by name **and** subType. It uses the existing `GetComponents` (name filter) from the clientRegistrationPolicy change (PR #13), so no new Keycloak call is needed. It is used for:
  - create/update;
  - the parent component lookup;
  - deletion.
- **Deletion:** the terminator finds the component by name and subType and deletes it **by ID**. `DeleteComponent` now takes a component ID instead of a name; the terminator is its only caller. The interface signature types are unchanged, so the generated mock still compiles. `make mocks` would only rename the parameter.

**Cases:**

| Situation | Before | After |
|-----------|--------|-------|
| Spec matches a Keycloak default policy by name and subType (e.g. anonymous "Trusted Hosts") | default overwritten with `subType: ""` → policy inactive | default updated in place, stays `anonymous` and active |
| Two components share the name, with different subTypes | the first one found is overwritten | only the one with the spec's subType is updated |
| Only a broken leftover with the same name and `subType: ""` exists (realms already affected by the bug) | leftover updated, still inactive | a new component with the correct subType is created; the leftover stays inert and can be deleted by hand |
| Component without subType (key providers, LDAP, …) | matched by name | matched by name and empty subType: same result |
| Spec subType differs from what is stored in Keycloak | stored component overwritten | a new component is created with the spec's subType |
| CR deleted (strategy without `noDelete`) | first component with the name deleted | the component with the spec's name and subType deleted by ID; skipped if not found |

**Repair of already affected realms.** Deploying the fixed operator with the config unchanged recreates the active anonymous policies. It is the first step of the cleanup described in the conclusion (3.1).

**Tests:**
- `keycloakrealmcomponent_controller_test.go` (new): update of the matching subType among two same-named components; create when only another subType exists; update of a component without subType.
- `terminator_test.go` (new): delete by ID of the matching subType; skip when only another subType exists.
- `component_test.go`: `DeleteComponent` deletes by ID.

**End-to-end evidence (Keycloak 26.8.2, from scratch):**
- 0 registration policies with an empty subType in both realms;
- the anonymous defaults keep `anonymous`;
- anonymous registration returns `403`.

---

## 7. Missing `FromClient` / client scope is handled like a missing role

**File:** `internal/controller/keycloakscopemapping/keycloakscopemapping_controller.go` (`syncScopeMapping`, `syncClientScopeMapping`)

**Problem.**
- The controller recognises a missing dependency (a role, client or client scope that is not in Keycloak yet) by checking that the error message contains `not found` or `failed to find role with name` (`helper.IsNoMatchScopeMapping`). Such an error gets the handling of change 4: the deletion step still runs, then `Failed` with a linear retry.
- The messages for a missing `FromClient` and a missing client scope said `not fount …` (typo), so they were not recognised and were handled like any other error:
  - the reconcile returned before the deletion/finalizer step (`TryToDelete`);
  - the retry used controller-runtime's default exponential backoff (5 ms doubling, capped at 1000 s) instead of the linear backoff of change 4.
- Consequence: a mapping CR whose `FromClient` or client scope no longer exists in Keycloak could not be deleted. Every reconcile, including the one for the deletion, runs the sync first, failed on it, and never reached the finalizer removal. The CR stayed in `Terminating` until someone removed the finalizer by hand.
- Example: on the first kodjin run the `analytics-builder` client failed on a missing Secret, and 80 scope mappings reported `not fount syncClientScopeMapping FromClient analytics-builder` and were handled this way.

**Change.** The typo is fixed (`not found`). Nothing else in the code matched on the old text.

**Cases:**

| Situation | Before | After |
|-----------|--------|-------|
| `FromClient` / client scope exists | unchanged | unchanged |
| `FromClient` / client scope created later by another CR | `Failed`, exponential retry | `Failed`, linear retry (10 s, 20 s, 30 s, …), `failureCount` grows, `Completed` once it exists |
| Mapping deleted after its `FromClient` / client scope is gone from Keycloak | finalizer never removed, CR stuck in `Terminating` | terminator runs, finalizer removed |
| Mapping that never synced is deleted | finalizer never added, CR deleted | finalizer added on the first attempt; the terminator is a no-op (no `status.id`), finalizer removed |

When the mapping had synced before, the terminator runs with the old `status.id`:
- with `clientScope` set, the delete call does not use the `FromClient` at all;
- with `client` set, Keycloak answers 404 for the missing `FromClient`, which the terminator treats as "skip".

**Trade-offs** (the same as change 4 already has for a missing role):
- **Retry timing.** For a dependency that appears within minutes, both backoffs pick it up after about the same time. Linear backoff has no cap: when a dependency is missing for a long time, the next retry is further away (about 70 min after a day of failures, against at most 16.7 min before). The operator does not watch clients, so a late fix is picked up at the next retry. A change to the mapping's spec or an operator restart retries immediately.
- **Logging.** Before, the error was returned to controller-runtime, which logs `Reconciler error` on every retry. Now the error is reported only in the CR status (`phase: Failed`, `status.error`, `failureCount`).

**Tests:** `keycloakscopemapping_controller_test.go`: the `FromClient` is not found → `Failed` with the `not found` message, requeue after 10 s, and the deletion step is called.

**End-to-end evidence (Keycloak 26.8.2).** Two test mappings with the same missing `FromClient`, one with `clientScope` and one with `client`, without the `preserve-resources-no-delete` annotation:
- applied before the `FromClient` existed: both `Failed` with the `not found` message, `failureCount` growing, finalizer added;
- the `FromClient` created: both `Completed`, the role mapped in Keycloak;
- the `FromClient` deleted in Keycloak, then the CRs deleted: both deleted. The terminator logged "Scope mapping has been deleted" for the `clientScope` mapping and "Scope mapping not found, skipping deletion." for the `client` mapping.
