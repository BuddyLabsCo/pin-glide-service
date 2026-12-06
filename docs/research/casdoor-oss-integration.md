# Casdoor OSS integration prerequisites

Research for [Validate Casdoor OSS integration prerequisites](https://github.com/BuddyLabsCo/pin-glide-service/issues/113), part of the [Provider-independent identity and receiver-oriented service contracts map](https://github.com/BuddyLabsCo/pin-glide-service/issues/112). Evidence collected 2026-12-06.

**Conclusion:** Retain Casdoor OSS as the identity broker. A local test completed browser login, secretless authorization-code exchange with PKCE, and signed ID-token validation on PostgreSQL 18. QQ has a documented integration path but requires independent Tencent approval and live acceptance before release. No paid Casdoor feature was required for the tested flow.

## Prerequisite findings

| Prerequisite | Documented contract | Runtime evidence |
| --- | --- | --- |
| Native public client | Authorization code, S256 PKCE, no client secret in the exchange | Passed using a browser and loopback callback |
| Trusted identity | Signed OIDC ID token; stable subject within an issuer | Verified RS256 signature, issuer, audience, expiry, nonce and persisted subject |
| Self-hosting and licensing | Apache-2.0 OSS container; PostgreSQL driver | Started v4.34.0 with PostgreSQL 18.6; no license activation |
| Synthetic users | File-based organization, application, user and certificate initialization | Pre-seeded password login passed twice; subject survived restart |
| QQ browser login | Built-in Tencent QQ OAuth provider; provider-side application and approval required | Documentation only; no provider credentials or real account used |

## Public-client OIDC

Casdoor publishes a discovery document at `/.well-known/openid-configuration`. It also offers application-specific discovery and JWKS endpoints for applications with their own signing certificates. The metadata advertises authorization-code flow, `none` client authentication and S256 PKCE. Its OAuth documentation explicitly permits omitting the client secret when using PKCE. [OIDC discovery](https://casdoor.ai/docs/how-to-connect/oidc-client/) · [OAuth 2.0 PKCE](https://casdoor.ai/docs/how-to-connect/oauth/#pkce)

The Sender should use the system browser with a native OIDC library, a registered callback, S256 PKCE, state and nonce. It must not carry a client secret, collect provider passwords or embed provider SDKs. [RFC 8252](https://www.rfc-editor.org/rfc/rfc8252) establishes the browser and native-app practices.

Configure one dedicated, non-shared application for Pin Glide, with a restricted redirect list and only required grant types. Use a claimed HTTPS callback where practical on Android. Check the actual redirect configuration with the pinned release and client library; the local test only exercised loopback. Casdoor supports application-specific metadata whose issuer remains the backend host, so a library that constructs discovery URLs solely from the issuer may need explicit metadata configuration or an organization-specific issuer. [Application settings](https://casdoor.ai/docs/application/terminology/) · [Application and organization discovery](https://casdoor.ai/docs/how-to-connect/oidc-client/#discovery-endpoints-of-a-single-application)

## Trusted Account identity

OIDC defines the combination of `iss` and `sub` as the durable identity key. Casdoor documents `sub` as its user ID and distinguishes that UUID from the organization/username and linked external-provider identifiers. [OIDC Core §5.7](https://openid.net/specs/openid-connect-core-1_0.html#ClaimStability) · [Casdoor token formats](https://casdoor.ai/docs/token/overview/) · [Casdoor core concepts](https://casdoor.ai/docs/basic/core-concepts/)

Recommendations for the identity specification:

- Resolve an Account from the verified issuer and subject, not an email address, username, display name, provider-specific ID or client-provided Account ID.
- Configure a canonical issuer, known application audience and asymmetric signing certificate. Verify signature using that issuer's trusted JWKS, allowed algorithm, issuer, audience, time claims and applicable authorized-party and nonce checks. Bind the authentication proof to the intended login session. [OIDC Core §3.1.3.7](https://openid.net/specs/openid-connect-core-1_0.html#IDTokenValidation)
- Distinguish identity authentication from API access. Casdoor issues distinct access and ID tokens; the ID token identifies the signed-in person, not authorization for general API calls. The next specification must settle the one-time Service login proof, freshness and replay controls, and Service-issued device credentials. [Casdoor token overview](https://casdoor.ai/docs/token/overview/)
- Request only necessary scopes and prefer `JWT-Standard` or explicitly selected attributes. Service continues to own Account-scoped Device Registrations, Pairings, authorization and revocation. Casdoor roles, provider affiliation and mutable profile claims must not grant access to those resources.
- Different providers map to the same Account only when Casdoor links them to the same user. Provider linking, account recovery and deletion policy require their own design; do not infer sameness from contact details.

## License and deployment

The [v4.34.0 license](https://github.com/casdoor/casdoor/blob/v4.34.0/LICENSE) is Apache 2.0. Self-hosting the OSS release does not require a paid identity-platform license; hosting, maintenance and upstream-provider approval remain separate obligations. Retain required notices if redistributing the software.

Casdoor provides the `casbin/casdoor` image and reads its configuration from `/conf/app.conf`. The documented container runs on port 8000 as UID/GID 1000. Configure a reachable database, initialize the administrator password securely, and use a public HTTPS origin behind a reverse proxy. [Docker deployment](https://casdoor.ai/docs/deployment/docker/) · [Versioned configuration](https://github.com/casdoor/casdoor/blob/v4.34.0/conf/app.conf)

PostgreSQL is a supported XORM backend. Create the database before starting Casdoor; set `driverName=postgres`, `dataSourceName` with a `dbname` parameter, and `dbName` to the same database name. [PostgreSQL installation](https://casdoor.ai/docs/basic/server-installation/#postgresql)

The [existing Service Compose deployment](../../deploy/compose/docker-compose.yml) uses PostgreSQL 18. The test below verifies the same major version, not the exact project-specific image. Reuse the PostgreSQL installation with a separate Casdoor database and dedicated role, rather than mixing Casdoor tables and the Service schema. Casdoor owns its schema initialization and upgrades. Persist and back up its data and signing keys; keep the database credentials, provider secrets and signing private keys server-side. Pin the deployed version and review upgrades before adopting them.

## Synthetic identity provisioning

Casdoor loads a JSON or YAML file with organizations, applications, users and certificates at startup. The [initialization documentation](https://casdoor.ai/docs/deployment/data-initialization/) and [v4.34.0 template](https://github.com/casdoor/casdoor/blob/v4.34.0/init_data.json.template) define this mechanism.

For routine integration tests, use a dedicated test organization, application, non-administrator users with synthetic passwords, and an isolated database. Enable password login only for the test application; disable public signup and external providers. Generate disposable secrets and a signing certificate. Exercise the same OIDC path that the Sender uses, rather than relying solely on a Synthetic Smoke Identity inserted into the Service database.

Use `initDataNewOnly=true` for restart safety. With neither this option nor merge mode enabled, Casdoor recreates existing objects from the file. **The seed user ID is not authoritative:** v4.34.0 generates a fresh UUID when it creates a user, even if the file includes an ID. This was observed during the test and matches [the versioned initialization source](https://github.com/casdoor/casdoor/blob/v4.34.0/object/init_data.go#L502-L536). Tests should derive the expected subject from the provisioned user or verified token, not assume a fixed UUID across fresh databases. Never recreate production identities during ordinary restarts.

## QQ browser-login prerequisites

Casdoor's [Tencent QQ provider guide](https://casdoor.ai/docs/provider/oauth/Tencent/) specifies an approved QQ Connect developer account, an application with a client ID and secret, and a callback such as `https://<casdoor-host>/callback`. Add the Tencent QQ OAuth provider to the Casdoor application and enable provider sign-in, and provider signup if first-time users should be provisioned.

Tencent separately documents these requirements:

- Register a developer account, submit individual or company details and obtain approval. [Developer registration](https://wiki.connect.qq.com/成为开发者/)
- Apply for a **website** application with the actual name, domain and callback. Obtain its appid and appkey; QQ's server-side OAuth credentials belong to Casdoor, not the Sender. [Website OAuth preparation](https://wiki.connect.qq.com/准备工作_oauth2-0/)
- Provide a working website and QQ sign-in entry consistent with Tencent's branding and review rules. Tencent's website review documentation requires matching MIIT filing information for the website and callback. It also provides a separate [international-domain contact procedure](https://wiki.connect.qq.com/开发者反馈/). Confirm the applicable approval route rather than assuming an exemption. [Application review requirements](https://wiki.connect.qq.com/网站审核规范/)
- Ensure Casdoor's server can reach QQ's authorization/token/profile service at `graph.qq.com`. The browser must be able to reach the login pages and the configured HTTPS callback. [Tencent website preparation](https://wiki.connect.qq.com/准备工作_oauth2-0/)

This is a broker-to-QQ website integration, not the existing Android QQ SDK callback contract. The Sender talks only to Casdoor over OIDC. The QQ application approval, domain eligibility and actual browser federation remain release prerequisites, not prerequisites for synthetic local OIDC tests. Neither the Casdoor nor Tencent documentation guarantees approval for this project.

## Local runtime evidence

Environment: official image [v4.34.0](https://github.com/casdoor/casdoor/releases/tag/v4.34.0), pulled digest `sha256:56c0c35faf8ad48109357a9eda930266abb6a65a01770727399797e06c3230bd`; `postgres:18-alpine` (reported PostgreSQL 18.6). Two dedicated containers, disposable PostgreSQL storage, separate Docker networks, host HTTP bound to loopback only. The local browser session was restricted to loopback. No production deployment, real provider, SMS, external identity or production secret was involved.

Configuration used a dedicated organization and application, `JWT-Standard`, a locally generated RS256 certificate, a generated client ID and server-held secret, and a non-admin synthetic user. Signup was disabled. The startup file loaded successfully; the container health check passed.

A small temporary OIDC client read application discovery, generated fresh S256 PKCE, state and nonce values, and started a loopback callback. The browser signed in with the seeded password. The client exchanged the returned code without sending a secret, then used PyJWT and the advertised JWKS to verify the ID token.

| Observation | Result |
| --- | --- |
| Application discovery | HTTP 200; advertised `none` and `S256`; issuer matched local origin |
| Browser password login and callback | Passed; returned state matched |
| Authorization-code token exchange | HTTP 200 on two logins; no client secret sent |
| ID token | RS256 signature, expected issuer and audience, expiry, issued-at and nonce validated; `tokenType=id-token` |
| Subject | First login revealed a generated UUID rather than the supplied seed UUID; it matched the persisted Casdoor user |
| Restart with new-only initialization | Second login with a fresh browser session returned the same UUID |
| UserInfo | Second login returned the same `sub` as the validated ID token |

An initially internal-only Docker network did not publish the app's port to the host. Adding a separate bridge for the app with a loopback-published port resolved this local setup problem; the PostgreSQL container remained on the internal network. It does not affect the selected architecture.

The test containers, networks, temporary files, downloaded image and browser session were removed. No exploit, negative security or production acceptance tests were performed.

## Remaining gates

- **Service identity contract:** decide the exact login proof and session binding; implement server-side validation and Account-scoped authorization without provider-specific paths. Agree on subject preservation and account linking before implementation.
- **Deployment acceptance:** exercise the pinned release with the repository's exact PostgreSQL image, HTTPS reverse proxy, persistent storage, signing-key lifecycle and backup/restore. Verify health and startup dependencies.
- **Sender acceptance:** exercise the actual Android system-browser callback and client library, including cancellation and normal failure handling. The local Python callback is not evidence for Android deep links or an end-to-end Service session.
- **QQ release acceptance:** acquire the approved website application and callback registration, then verify real QQ federation and first/repeat sign-in with an authorized test account. No production credentials were requested or used in this research. Tencent approval or domain ineligibility could block QQ rollout, but does not invalidate provider-independent OIDC or synthetic testing.

There is no observed blocker to the selected Casdoor OSS architecture. Keep live provider rollout separate from the Service specification and routine integration-test gates.
