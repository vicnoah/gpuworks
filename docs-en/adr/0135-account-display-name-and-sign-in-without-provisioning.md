# ADR 0135: Accounts Have a Display Name; a Connector Can Complete a Sign-in Only for a Linked Identity

Date: 2026-12-07 · Status: Proposed (adds to [ADR 0085](0085-external-identity-connectors.md) decisions 4, 5 and 6; tenant rules per [ADR 0094](0094-tenant-as-ownership-scope.md) decision 9; how account writes are recorded is shared with [ADR 0104](0104-audit-events.md))

## Background

An account has only a username. The username is the login name and is unique within the tenant (ADR 0094 decision 3), and the console calls a person by it alone. An account created through an [identity connector](../dev/extensions.md#身份连接器) therefore has to pick one of two usernames:

- the name from the identity source: readable, but it collides, and the second person with the same name is refused with `IDENTITY_USERNAME_TAKEN` at sign-in;
- the identity source's immutable id (for example `<source>-<userId>`): it does not collide, but nobody in the console can tell who it is.

`accounts.Profile` has carried `DisplayName` since ADR 0085. The core checks it, then drops it.

The other gap is at the end of a sign-in. Once a connector has verified a person, it can only end in `Host.CompleteSignIn`: without a link, whether an account is created is up to the site policy `auth.external.provision` (ADR 0085 decision 5). A connector's availability can be read-only, though: reads are served and writes are refused. Creating an account is a write; a linked person signing in writes nothing to the account. The connector has no way to let only linked people sign in at such a time without creating new accounts. `auth.external.provision: existing` cannot do it: it applies to every connector of the server, and changing it means editing `server.yaml` and restarting.

## Decision

1. **A display name is an optional, human-readable name on an account.**
   - New column `users.display_name`: text, `NOT NULL`, default the empty string, which means none. It is a new fact that cannot be derived from existing data: the username is the login name, and the subject is the identity source's opaque id.
   - It is not unique and not indexed. Sign-in, finding an account, linking an external identity, permissions and every judgement of identity never read it; they go by the account id, the username and `(source, subject)`. It belongs to the account's tenant with the `users` row, and adds no unique key (ADR 0094 decision 9.2).
   - A display name can equal someone else's, or someone else's username, so wherever the console calls an account by it, the username can be seen too.

2. **One rule, which all three write paths go through.**
   - Surrounding white space (Unicode white space characters) is removed first. What is left must be valid UTF-8, at most 128 characters, with no control characters. Format characters such as zero-width joiners and direction marks are accepted: combined emoji and the normal spelling of some scripts need them (the same rule ADR 0085 applies to a profile's display name).
   - Empty after the white space is removed means clearing it.
   - The rule is written once, in the leaf package `internal/server/displayname`; every store write goes through it. The database also has `CHECK (length(display_name) <= 128)` as a backstop.
   - When the rule is not met, the administrator's and the account's own routes answer `DISPLAY_NAME_INVALID{max}` (400); a connector gets `EXTERNAL_IDENTITY_INVALID`, as for the profile's other fields.

3. **Who writes it.**
   - **An administrator**: `PUT /api/v1/users/{id}/display-name` with the body `{"display_name": "…"}`, action `users.manage`, login sessions only. The account is looked up in the caller's tenant; an id of another tenant answers 404 `USER_NOT_FOUND`. Any account can be changed, administrators and accounts linked to an external identity included. For the latter, the connector writes over it at the next directory sync.
   - **An identity connector**, through `accounts.Profile.DisplayName`:
     - written when the core creates an account: when `SignIn` and `CompleteSignIn` create one under `provision: auto`, and when `Upsert` creates one;
     - `Upsert` on a linked account writes it when it differs from the current value, and an empty one in the profile clears it. The directory is where the person's display name comes from, as with the username;
     - a connector cannot change what the console calls an administrator (ADR 0085 decision 4): `Upsert` on an administrator keeps the display name, writing nothing and failing nothing, and answers the stored value; a rename is still refused with `IDENTITY_PROTECTED_USER`. It does not fail because after the upgrade every account's display name is empty, and a connector whose directory names its administrators must not fail every sync for it. The store's write reads the role in the writing transaction and still answers `IDENTITY_PROTECTED_USER` for an administrator, which covers an account that became one after the role was read;
     - a sign-in never changes an existing account's username or display name.
   - **The account itself**: `PUT /api/v1/auth/display-name` with the same body, login sessions only; it answers what `GET /api/v1/auth/me` answers.
     - Open only to an account linked to no external identity (a local account). For a linked account, the identity source decides the display name, and the next sync would write over the account's own change, so it is refused with `DISPLAY_NAME_SET_BY_IDENTITY_SOURCE` (403). The check reads the links in the writing transaction.
     - Whether the account can change it is computed by the server and sent as `can_set_display_name` of `/auth/me`; the console shows the entry by it alone.

4. **The DTOs that carry it.**
   - `dto.User` (`GET /api/v1/users`, and the writes that answer an account: disable, enable, lock, unlock, revoke API keys, set the display name): `display_name`, `""` when there is none.
   - `GET /api/v1/auth/me` and `PUT /api/v1/auth/display-name`: `display_name` and `can_set_display_name`.
   - `accounts.Account` as a connector reads it (the answers of `List` and `Upsert`): `DisplayName`.
   - Not carried:
     - `dto.ExternalIdentity`: it is a link, not an account;
     - the `username` of terminal session records: it is the login name at the moment the session opened;
     - the `user_id` of API keys, batches and benchmarks: the console does not call people by name there;
     - the `user_name` of usage analytics: giving the display name there too is step 3.
   - The account menu in the console header calls the current user by the display name, or by the username when there is none; the menu shows the username too. When the account can change its display name, the menu has a "Display name" item.

5. **How a change is recorded.**
   - Today account changes write an `account changed` log line. For a display name, `action` is `display_name`:
     - an administrator's and the account's own change carry `actor_user_id` and `target_user_id`, which are equal for the account's own change;
     - a connector's change carries `actor_module`, `source` and `target_user_id`.
   - The line carries neither the new nor the old value, for the same reason the subject is never logged: it is what a person is called, and the account is already named by its id.
   - Once ADR 0104's audit events are implemented, each of the three writes appends one event in its writing transaction, under the same rules as account writes of its kind:
     - the administrator's route is a route event, action `users.manage`;
     - the account's own change is an event of the account itself, as `auth.password` is;
     - a connector's change is an event with `actor_kind` `extension`, as `Upsert`'s rename is.
   - The event names the account (id and username) and carries neither the new nor the old value either: the account row holds the current value, and an append-only chain that cannot be rewritten should not keep a second history of what a person is called. This ADR does not depend on the audit implementation.

6. **Completing a sign-in only for a linked identity.**
   - The outcome is kept apart from writing the response: `Accounts().OutcomeWithoutProvisioning(source, subject, profile, handle)` computes the sign-in's outcome (`accounts.SignInOutcome`) without writing a response, and a compiled module's connector ends in `Host.FinishSignIn(w, r, source, outcome)`, which writes the ticket redirect or the refusal. Where no browser is involved, it uses `Accounts().SignInWithoutProvisioning(source, subject, profile, handle)`.
   - `CompleteSignIn` is unchanged: it sends the browser where `FinishSignIn` with the outcome of `Accounts().Outcome(…)` would. There is no `Host.Complete…` per way of signing in: once ADR 0094 step 3 gives `Accounts` a tenant (`Accounts().In(tenant)`), the one `FinishSignIn` serves every outcome in every tenant, and no variant needs a tenant twin.
   - `FinishSignIn` writes only what the core computed: only package `accounts` makes an `accounts.SignInOutcome`, so a module can make up neither a ticket nor a refusal; an outcome that does not belong to this source the module declared (another source's outcome, the zero outcome, a source the module did not declare) is logged as an error and shown as `SERVICE_UNAVAILABLE` without params.
   - The outcome without provisioning differs from `Outcome` in one place: when `(source, subject)` has no link, it is always refused with `IDENTITY_NOT_PROVISIONED{source}`, whatever `auth.external.provision` says. A linked account is served as before: disabled and locked accounts are refused as before (`USER_DISABLED`, `ACCOUNT_LOCKED`), and administrators can sign in as before.
   - It writes nothing but the ticket: it creates no account and changes neither the username nor the display name.
   - The refusal takes the same path: the refusal cookie, then the sign-in page. `IDENTITY_NOT_PROVISIONED` is already in the closed set the sign-in page can show (ADR 0085 decision 6). Its text no longer says "this server creates no accounts", because both paths give it.
   - Use: while a connector's availability is read-only, it uses the outcome without provisioning; linked people sign in as before, and people without a link get no account from it. The connector picks which outcome to use by the availability it reads; the core does not judge that for it.
   - Plugin package connectors (ADR 0085 step 3) get the same choice when `sign_in` of `host.accounts` is implemented.

7. **Tenants.** Both mechanisms work within one tenant, as accounts do:
   - the two display-name routes read and write in the caller's tenant;
   - a connector's writes, and the lookup when there is no link, happen in the tenant `Host.Accounts` is bound to: the default tenant today, the connector's tenant after ADR 0094 step 3;
   - there is no read across tenants and no new unique key.

## Extension level

- The display name is an L1 fact on the core account; connectors write it through the existing `host.accounts` profile, and the contract only grows (ADR 0085's line on contract cost).
- Completing a sign-in only for a linked identity is a new outcome method on `accounts.Accounts` plus the new `FinishSignIn` on `app.Host`; `CompleteSignIn` is unchanged.
- For a server with no connector installed and no display name set, the answers only gain an empty `display_name` and `can_set_display_name`; sign-in behaves as before.

## Trade-offs

- **A separate display name vs the username doubling as what a person is called**: the username must be unique and people's names are not; one column cannot do both.
- **Storing the email too vs only the display name**: nothing judges or shows by email today, so by "persist only what is needed" it is not stored.
- **Refreshing the display name at sign-in vs writing it only on creation and directory sync**: refreshing at sign-in can add a write to every sign-in, and would make completing a sign-in while read-only no longer read-only. A connector without directory sync can call `Upsert` itself before completing the sign-in.
- **The core skipping creation by the availability of the callback route's feature vs the connector choosing explicitly**: a connector can have several features, and the core does not know which availability of which one means "no new accounts". An explicit method is easy to test, and a connector that always calls `CompleteSignIn` behaves exactly as before.
- **One `Host.Complete…` per way of signing in vs an outcome method plus one `FinishSignIn`**: with the former, each new way needs a tenant twin in ADR 0094 step 3; with the latter only `Accounts` carries the tenant, and one path writes the response.
- **Letting a linked account change its own display name vs refusing**: the next directory sync would silently write over the change; refusing with the reason is better than a change that disappears.

## Implementation status

Steps 1 and 2 are implemented; step 3 is not. In order:

1. (Implemented) The display name: `users.display_name` from migration 295, the rule package `displayname`, the three write paths, `dto.User` and `/auth/me`, `accounts.Account`, the console account menu, contract test `TestAConnectorSetsTheDisplayName`.
2. (Implemented) Completing a sign-in only for a linked identity: `Accounts().OutcomeWithoutProvisioning`, `Accounts().SignInWithoutProvisioning` and `Host.FinishSignIn`, contract tests `TestFinishSignInKeepsTheCoresChecks` and `TestASignInWithoutProvisioningRefusesAnUnlinkedIdentity`.
3. (Not implemented) Usage analytics rows give the account's display name too.

<!-- translation-source-sha256: da436a8ae6383fb829280399446b3841125951e399b447fda69590c5fb0fdbf3 # ADR 0135: Accounts Have a Display Name; a Connector Can Complete a Sign-in Only for a Linked Identity -->

<!-- translation-source-sha256: ea7139e0ed1e1039ed773dedfcd96a4e62a822392a7fd36a7f25ae8411ca91dd ## Background -->

<!-- translation-source-sha256: cb712aa1ad42f9d50dd4af403ed33a091a37543ae88f24a0d8a9cc774a611d9f ## Decision -->

<!-- translation-source-sha256: 71cd528f0291e4bc172d278fe3caebc7893c90570fb44f7276faca00714ed690 ## Extension level -->

<!-- translation-source-sha256: c9912c1a9fccbe53b72454df87128a5d7c8c20745653bab0a44aac7bbb6a7834 ## Trade-offs -->

<!-- translation-source-sha256: 34b54b7f3a9d73407fffeeced7194c48b75f0d2d30e3e0eea2d3e64574920f91 ## Implementation status -->
