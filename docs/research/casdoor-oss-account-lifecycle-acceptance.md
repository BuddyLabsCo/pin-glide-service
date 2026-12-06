# Casdoor OSS account lifecycle acceptance

**NO-GO for the proposed standard Casdoor OSS integration.** Independent enrolled-factor step-up works. The full stable-subject lifecycle and restricted profile/status contracts fail acceptance. Do not weaken the approved [identity decision (#114)](https://github.com/BuddyLabsCo/pin-glide-service/issues/114) to accommodate these gaps.

This report resolves the research gates in [#119](https://github.com/BuddyLabsCo/pin-glide-service/issues/119), building on the [prior runtime evidence](https://github.com/BuddyLabsCo/pin-glide-service/blob/d0066aa17d8902605db7af1e0e0f5b32246bd1c1/docs/research/casdoor-oss-account-lifecycle.md). PASS means the pinned release demonstrates the required capability under stated constraints. FAIL rejects the proposed path, not every possible future integration.

## Acceptance matrix

| Approved requirement | Result | Evidence and constraint |
| --- | --- | --- |
| Distinguish fresh local OIDC authentication from session reuse | PASS | Prior signed ID-token test: authentication time stayed constant across silent reuse and advanced after a password challenge. |
| Fresh upstream federated authentication through OIDC alone | FAIL | Provider-specific prompt behavior; no live provider credentials available. Do not infer owner authentication from a new broker token. |
| Independent fresh owner authentication | PASS | Enrolled TOTP challenge and one-time, operation-bound proof redemption succeeded without upstream authentication. Requires an independently trusted enrollment. |
| Disable and re-enable notifications with stable subject | PASS | Prior runtime delivered both dedicated events with the same UUID. Pinned code emits events after persisting the state change. |
| Permanent deletion notification with stable subject across supported workflows | FAIL | Prior runtime did not establish a reliable UUID on all deletion events. New soft-delete and restore test retained the same UUID; the ordinary delete audit event does not distinguish permanent deletion from soft deletion by itself. |
| Authenticated webhook delivery, retry and visible failure | PASS | Prior runtime verified the configured shared header, retry after transient failure, delivery tracking and duplicate/out-of-order delivery. New runtime observed a terminal failure. Require HTTPS and header verification in deployment. |
| Successful manual replay | FAIL | Pinned source supports replay and the admin API accepted the command. The isolated receiver remained unreachable under the default outbound policy, so successful replay was not established. |
| Duplicate-safe and out-of-order lifecycle handling without polling | FAIL | The provider supports retry and can deliver repeated or reordered events. The approved authoritative reconciliation path requires a restricted status lookup; that path fails below. Actual Service processing is outside this research. |
| Stable-subject lookup: profile and authoritative status | PASS (capability only) | Prior runtime verified UUID lookup, forbidden state, hard-deletion absence and a new UUID on re-registration. New runtime verified soft-deleted status and restoration. These observations used administrative authority, which is not acceptable for the profile integration. |
| Least-privilege private-profile/status access and approved field allowlist | FAIL | Non-admin caller with an approved GET-only API permission could not read another private synthetic account. Application credentials returned 182 fields, including non-approved populated data, and have organization-administrator authority. |
| Distinguish authoritative absence from unavailable or unauthorized lookup | PASS (capability only) | Authorized hard-deletion lookup returned application status `ok` with null data; prior transport failure produced an error; restricted private lookup returned application status `error`. Never convert an error to absence. |
| All approved integration requirements without paid features or policy changes | FAIL | Step-up and specific lifecycle/lookup capabilities run in OSS, but the complete lifecycle, replay and access-minimization gates do not pass. |

## Fresh owner authentication

The follow-up used the official `casbin/casdoor:v4.34.0` image (digest `sha256:56c0c35faf8ad48109357a9eda930266abb6a65a01770727399797e06c3230bd`), PostgreSQL 18.6 and source commit [fca343e7](https://github.com/casdoor/casdoor/tree/fca343e7bde73e0cedb4df31027b5e8b080249b1). No license activation, real users, external identity credentials or production resources were involved.

A synthetic non-admin account signed in with its own local password and enrolled through the normal MFA setup initiation, verification and enablement APIs. The application enabled TOTP-only step-up. The existing signed-in session listed the enrolled factor; a fresh TOTP code generated a proof without another login. The application redeemed it through the supported server endpoint. All these calls returned HTTP 200 and application status `ok`. A second redemption returned application status `error`, indicating that Casdoor had consumed the proof.

The redeemed claims matched the stored account UUID, application audience and unique synthetic operation context. They included `tokenType=step-up`, `mfa_type=app`, `amr=[mfa, otp]`, a unique `jti`, `auth_time=iat=1796570791` and `exp=1796571091` (300-second lifetime). The [pinned proof implementation](https://github.com/casdoor/casdoor/blob/fca343e7bde73e0cedb4df31027b5e8b080249b1/object/mfa_step_up.go#L260-L362) signs the issuer and subject and enforces signature, audience, expiry, action when supplied, and single redemption. See the [supported workflow](https://casdoor.ai/docs/user/step-up-mfa/).

Accept the enrolled-factor capability, not upstream freshness or the eventual Service authorization implementation. Before allowing security revocation or Receiver recovery, require a trusted enrollment, explicit confirmation, verified issuer and current Account subject, a short-lived unique context bound to the exact operation, and single-use consumption. Do not issue or renew M/U/F from a step-up proof. Keep any application redemption credential out of clients; the documented alternative is local signature verification with durable one-time proof consumption. Live federation and the enrollment/recovery policy of federated owners were not exercised.

## Lifecycle coverage and reliability

The prior report established stable UUIDs for dedicated forbid/unforbid events. The [persisted-state event trigger](https://github.com/casdoor/casdoor/blob/fca343e7bde73e0cedb4df31027b5e8b080249b1/object/user.go#L1406-L1421) distinguishes those transitions, whereas [deletion](https://github.com/casdoor/casdoor/blob/fca343e7bde73e0cedb4df31027b5e8b080249b1/object/user.go#L1473-L1518) lacks an equivalent common post-delete subject event. Supported administrative deletion and other deletion workflows cannot be accepted as uniformly covered by the ordinary User API audit event.

In a separate synthetic organization with [soft deletion](https://casdoor.ai/docs/organization/overview/#soft-deletion) enabled, the ordinary administrative workflow produced these results:

| Operation | Authorized UUID lookup | Queued event (same UUID) |
| --- | --- | --- |
| First delete | `isDeleted=true` | `delete-user`, request object had `isDeleted=false` |
| Restore | `isDeleted=false` | `update-user` |
| Delete again | `isDeleted=true` | `delete-user` |
| Delete soft-deleted account | `ok`, null data | `delete-user`, request object had `isDeleted=true` |

The same UUID survived restoration. This contradicts treating every deletion event as a permanent Service Account deletion. The prior hard-delete test confirms that a new registration after permanent deletion gets a new UUID. Accept permanent-deletion semantics only with an explicitly validated event/status contract and a policy excluding restoration as deletion. No mutable name mapping, periodic polling or assumptions about event ordering are acceptable.

Retry and replay act on stored delivery events, not on every underlying lifecycle mutation. In the follow-up, an isolated HTTP receiver was rejected by Casdoor's default outbound network policy. Event history showed `Failed` after one configured attempt, and the administrator's replay returned `ok` but did not yield a successful delivery. No outbound protection was relaxed. The [worker](https://github.com/casdoor/casdoor/blob/fca343e7bde73e0cedb4df31027b5e8b080249b1/object/webhook_worker.go#L223-L315) implements bounded retry, terminal failure and replay. The earlier run demonstrated transient retry, but this follow-up does not establish successful replay under an accepted deployment configuration.

The resulting integration must authenticate HTTPS events, handle repeats and reorderings, expose failures to operators and reconcile ambiguous state using authoritative lookup. Delivery tracking alone does not establish complete event coverage.

## Least-privilege profile and status

The [public API documentation](https://casdoor.ai/docs/basic/public-api/) assigns machine client credentials administrative rights in their organization; user access tokens and access keys inherit the authority of their principal. The pinned [application identity implementation](https://github.com/casdoor/casdoor/blob/fca343e7bde73e0cedb4df31027b5e8b080249b1/object/user_util.go#L1198-L1239) confirms the application administrator role.

In the private-profile organization, a separate synthetic non-admin reader signed in. An administrator created a Casbin model and enabled an approved [API permission](https://casdoor.ai/docs/permission/permission-configuration/) for that reader, limited to GET User API. The authorized administrative lookup of the target UUID returned `ok`. The reader's lookup returned HTTP 200, application status `error`, message `Unauthorized operation`, no data. The [User controller](https://github.com/casdoor/casdoor/blob/fca343e7bde73e0cedb4df31027b5e8b080249b1/controllers/user.go#L231-L282) enforces private-profile access independently of endpoint permissions. The [strict user permission check](https://github.com/casdoor/casdoor/blob/fca343e7bde73e0cedb4df31027b5e8b080249b1/object/check.go#L501-L548) requires self or administrative authority for a private target.

The application credential returned 182 JSON fields, including the synthetic biography, beyond the six approved profile attributes and status. [Account item filtering](https://github.com/casdoor/casdoor/blob/fca343e7bde73e0cedb4df31027b5e8b080249b1/object/user.go#L840-L906) controls field visibility, not the caller's administrative authority or a dedicated response projection. The pinned [OIDC UserInfo endpoint](https://github.com/casdoor/casdoor/blob/fca343e7bde73e0cedb4df31027b5e8b080249b1/controllers/account.go#L924-L946) can return selected claims for a signed-in user, but cannot establish independent current Account status for a Receiver that never signs in to Casdoor. The prior research also ruled out Enterprise delegated administration as an OSS option. No supported restricted credential satisfying all of private visibility, UUID lookup, status and field minimization was established.

Do not expose profiles publicly, grant the display-data path administrative rights, retain upstream credentials for Receivers, or cache profiles. An accepted design must derive the subject from M or current R, return only `sub`, `name`, `preferred_username`, `picture`, `email` and `email_verified` (null for unavailable optional values), and classify ambiguous errors as temporary failures without state destruction. U/F/B must not authorize profile access.

## Decision

Reject the pinned direct integration as proposed. There is no demonstrated design satisfying every approved gate without a new integration decision. Preserve the identity, device credential, revocation and privacy requirements; do not treat product capability gaps as permission to change them. The design must either establish a supported restricted identity integration with complete lifecycle coverage or reconsider the selected identity authority under the same requirements. Research only; no Service changes or release acceptance.
