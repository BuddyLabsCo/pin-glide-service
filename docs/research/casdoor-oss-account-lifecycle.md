# Casdoor OSS account lifecycle and profile access

Research for [issue 119](https://github.com/BuddyLabsCo/pin-glide-service/issues/119), following the [identity decision](https://github.com/BuddyLabsCo/pin-glide-service/issues/114) in the [Wayfinder map](https://github.com/BuddyLabsCo/pin-glide-service/issues/112). Evidence collected 2026-12-06 against [Casdoor v4.34.0](https://github.com/casdoor/casdoor/releases/tag/v4.34.0), source commit `fca343e7bde73e0cedb4df31027b5e8b080249b1`. The [prior integration research](https://github.com/BuddyLabsCo/pin-glide-service/blob/bc6fb664c203cc7598c277544dabe51136d37e1f/docs/research/casdoor-oss-integration.md) established the basic OIDC and PostgreSQL prerequisites.

**Result:** Local OIDC authentication freshness, dedicated forbid/unforbid notifications, authenticated webhook delivery, retry and UUID-based status lookup work in the pinned OSS release. Three requirements remain open: upstream authentication freshness or a runtime-verified independent factor, reliable subject identification for all deletion paths, and restricted server-side profile/status access without administrative rights.

| Requirement | Evidence and result |
| --- | --- |
| Fresh authentication against Casdoor | Runtime passed for password sign-in and browser session reuse |
| Fresh authentication at federated providers | Not verified; independent step-up MFA exists in pinned source |
| Disable and re-enable notification | Runtime passed with dedicated events and stable UUID |
| Delete notification | Runtime passed for the User API; subject is conditional on request data |
| Trusted delivery, retry and duplicate/order handling | Shared header and retries observed; delivery is not exactly once or strictly ordered |
| Profile and status by stable subject | Runtime passed with organization-administrator application credentials only |
| Least-privilege lookup of approved fields | Not established; administrative API is broader than the approved contract |
| Authoritative absence versus unavailable service | Runtime distinguished completed lookup with null data from a transport failure |

## Fresh owner authentication

[OpenID Connect Core](https://openid.net/specs/openid-connect-core-1_0.html#AuthRequest) defines `prompt=login`, `max_age` and the `auth_time` claim. Authentication time differs from token issuance time. Casdoor implements the session freshness check in [token_oauth_util.go](https://github.com/casdoor/casdoor/blob/v4.34.0/object/token_oauth_util.go#L119-L130), stores the authentication timestamp separately in [auth.go](https://github.com/casdoor/casdoor/blob/v4.34.0/controllers/auth.go#L135-L149), and includes it in the signed [JWT](https://github.com/casdoor/casdoor/blob/v4.34.0/object/token_jwt.go#L783-L785).

The local test used the same synthetic user and browser session with session and auto-sign-in enabled. Each authorization-code exchange used S256 PKCE, a new state and nonce, and no client secret. Signature, issuer, audience, expiry, nonce and UUID subject checks passed.

| Authorization request | Observed browser behavior | Signed ID-token timestamps |
| --- | --- | --- |
| Ordinary initial sign-in | Entered password | `auth_time` and `iat` equal |
| Ordinary subsequent sign-in | Reused session without credentials | Same `auth_time`; `iat` advanced by 3 seconds |
| `prompt=login`, `max_age=0` | Displayed sign-in form; entered password | `auth_time` advanced by 15 seconds from initial sign-in |
| `max_age=0` alone | Requested sign-in again | No token exchange completed for this request |

These observations establish a distinction for Casdoor-local credentials, not for federated sessions. The [release notes](https://github.com/casdoor/casdoor/releases/tag/v4.34.0) and [provider implementation](https://github.com/casdoor/casdoor/blob/v4.34.0/web/src/auth/Provider.ts#L450-L495) confirm that upstream prompt support depends on the provider. A recent broker authentication time alone does not establish that an upstream provider challenged the owner. Actual QQ and other federation acceptance remains open.

Casdoor documents [step-up MFA](https://casdoor.ai/docs/user/step-up-mfa/) as a separate check against an enrolled factor without a new sign-in. The pinned [application settings](https://github.com/casdoor/casdoor/blob/v4.34.0/object/application.go#L195-L198), [controller](https://github.com/casdoor/casdoor/blob/v4.34.0/controllers/mfa_step_up.go) and [proof implementation](https://github.com/casdoor/casdoor/blob/v4.34.0/object/mfa_step_up.go#L259-L362) contain this feature. The contract includes an application-specific signed proof with subject, authentication time, factor method, action, expiry and unique ID. Server-side redemption consumes the proof once. TOTP offers an independent factor without SMS or external identity providers. Enrollment, verification and redemption were not exercised in this run; the step-up path remains a runtime acceptance gate. Do not equate a fresh token or a remembered MFA session with fresh owner authentication.

## Lifecycle notifications

The release provides `forbid-user` and `unforbid-user` as dedicated events, not just generic user updates. The [event selector](https://github.com/casdoor/casdoor/blob/v4.34.0/web/src/lib/setting.tsx#L2552) exposes them. [User updates](https://github.com/casdoor/casdoor/blob/v4.34.0/object/user.go#L1406-L1421) generate the events on a persisted forbidden-state change. The [event record builder](https://github.com/casdoor/casdoor/blob/v4.34.0/object/user_util.go#L1403-L1427) includes the affected user object.

The local test used legitimate organization-administrator API credentials to forbid, unforbid, and delete disposable users. A bootstrapped webhook selected the three events with a limited object-field filter. The receiving endpoint was within the isolated Docker network.

| Event | Runtime observation |
| --- | --- |
| `forbid-user` | Delivered with target UUID, organization, name and forbidden=true |
| `unforbid-user` | Delivered with the same UUID and forbidden=false |
| `delete-user` | Delivered with target UUID when the administrative delete request included it |
| `delete-user` with minimal owner/name request | Deletion succeeded, but the observed filtered record lacked the UUID |

The ordinary deletion event describes the User API request, unlike the dedicated forbidden-state events. The [delete controller](https://github.com/casdoor/casdoor/blob/v4.34.0/controllers/user.go#L579-L608) and [object deletion](https://github.com/casdoor/casdoor/blob/v4.34.0/object/user.go#L1473-L1518) do not establish a universal post-delete notification carrying the persisted subject. The [documented soft deletion option](https://casdoor.ai/docs/organization/overview/#soft-deletion) also permits restoring a deleted row. Its events and restoration behavior were not tested. The Service's permanent Account deletion requirement therefore needs an explicit lifecycle acceptance contract. A mutable organization/name is not equivalent to an issuer/UUID subject.

The [webhook configuration](https://casdoor.ai/docs/webhooks/overview/) supports custom headers, filtering, delivery history, retry and replay. The pinned [sender](https://github.com/casdoor/casdoor/blob/v4.34.0/object/webhook_util.go), [event storage](https://github.com/casdoor/casdoor/blob/v4.34.0/object/webhook_event.go) and [worker](https://github.com/casdoor/casdoor/blob/v4.34.0/object/webhook_worker.go) confirm these features. The worker checks for due deliveries every 30 seconds. It tracks response status, attempt count and terminal failure, and supports manual replay. Configured shared-secret headers were present and matched the receiver's expected value on all captured successful requests. Production HTTPS and receiver-side validation remain acceptance requirements; this test used isolated HTTP, not a signed event protocol.

During the generic `update-user` and `delete-user` test, the endpoint initially disconnected, then returned HTTP 503 once. Both update records reached Success after two attempts; deletion succeeded on its first attempt. The receiver observed a repeated record identifier and later received an earlier update after deletion. Casdoor also delivered the same deletion record to two subscriptions. The dedicated events each reached Success with HTTP 200 and one attempt. No exactly-once or strict ordering guarantee was established. Manual replay and retry exhaustion are source-confirmed, not runtime-tested. The approved duplicate-safe handling and authoritative state reconciliation remain necessary; delivery order alone cannot determine current Account status.

## Profile and authoritative status

The [User API](https://github.com/casdoor/casdoor/blob/v4.34.0/controllers/user.go#L169-L282) supports a lookup by organization and stable UUID. The [database lookup](https://github.com/casdoor/casdoor/blob/v4.34.0/object/user.go#L688-L704) distinguishes a missing row from a query error. The user object includes `id`, `displayName`, `name`, `avatar`, `email`, `emailVerified`, `isForbidden` and `isDeleted`. The approved Service profile names correspond to the [OIDC UserInfo mapping](https://github.com/casdoor/casdoor/blob/v4.34.0/object/user.go#L259-L276).

Runtime results using an authenticated organization-administrator application:

- The UUID matched the subject from the validated ID token.
- Lookup returned the same UUID throughout the forbid and unforbid transitions. The forbidden flag changed from false to true and back to false.
- After hard deletion, lookup of that UUID returned HTTP 200 with application status `ok` and null data.
- Recreating the same username produced a different UUID. The deleted UUID remained absent.
- Stopping the local Casdoor process caused a transport error rather than an authoritative null response.

This verifies lookup semantics with a known, authorized credential, not the required least-privilege integration. [Casdoor API authentication](https://casdoor.ai/docs/basic/public-api/) describes application credentials as organization-administrator access. The runtime response also contained a much broader user object than the allowlist. The same credential was capable of the ordinary administrative lifecycle operations above. Account-item view rules configure field visibility, not a dedicated read-only service credential. See [account customization](https://casdoor.ai/docs/organization/accountCustomization/). The [API permission system](https://casdoor.ai/docs/permission/permission-configuration/) exists, but no supported configuration was verified that combines private account visibility, UUID lookup, status access and only the required read authority. The pinned [delegated administrator implementation](https://github.com/casdoor/casdoor/blob/v4.34.0/ee/delegated_admin.go#L56-L65) requires Enterprise.

OIDC UserInfo can limit response fields through the application token-field configuration, but operates on the signed-in user's access token. It does not provide an independent account-status lookup for a Receiver using only a Service-issued credential. The pinned [UserInfo controller](https://github.com/casdoor/casdoor/blob/v4.34.0/controllers/account.go#L922-L946) and [field selection](https://github.com/casdoor/casdoor/blob/v4.34.0/object/user.go#L1520-L1605) define that contract. Casdoor's [MCP read scopes](https://casdoor.ai/docs/how-to-connect/mcp/authorization/) likewise do not establish the required UUID lookup and field projection; the pinned [get-user tool](https://github.com/casdoor/casdoor/blob/v4.34.0/mcpself/user.go#L36-L62) describes other lookup identifiers.

No least-privilege server-side profile/status API was demonstrated in OSS. This remains a requirement gap, not justification to grant broad administrative credentials or make profiles public. Application-level errors, unauthorized access, response masking, malformed responses and service unavailability must not be interpreted as a confirmed missing user. The transport-error case passed; an end-to-end Service error classification test remains open.

## Runtime scope and remaining gates

The official Docker image `casbin/casdoor:v4.34.0` had digest `sha256:56c0c35faf8ad48109357a9eda930266abb6a65a01770727399797e06c3230bd`. PostgreSQL reported 18.6. The isolated test used a fresh database, synthetic credentials, a generated RS256 certificate, a dedicated organization/application, a loopback browser callback and a local webhook receiver. No paid license activation, real accounts, private messages, production deployment or live provider credentials were involved. Disposable containers, storage, networks and browser session were removed.

Unresolved acceptance gates:

- Prove the freshness of any live federated login, or verify enrolled-factor step-up and one-time redemption with a synthetic user before adopting that path.
- Confirm authenticated lifecycle coverage, stable UUID identification across all supported deletion paths, retry exhaustion, manual replay, duplicate-safe handling and out-of-order reconciliation.
- Establish an appropriately restricted server-side profile/status access contract and validate authoritative absence against authorization and transient failures. No periodically scheduled Account polling was exercised or assumed.
- Exercise the eventual Service and client integrations, including the actual Android browser callback, before release.

These are capability findings only. They do not change the approved identity decision or select an implementation.
