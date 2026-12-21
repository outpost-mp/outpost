---
title: OAuth sign-in for connectors
status: Built (this PR); tested against stub servers only, untested against real hosted servers and on the real cluster
size: M
e2e: connoauth.py
---
Survey 2026-12b idea 7, owner approved 2026-12-21 as "off by default, but the option is there". An admin can sign a connector in on the MCP server's own sign-in page instead of pasting a header (the MCP authorization flow of 2025-11-25: OAuth 2.1 with PKCE S256, protected resource metadata, authorization server metadata or OpenID discovery, dynamic client registration or a typed client ID, resource indicators, refresh with rotation). Switch: **Allow OAuth sign-in for connectors** on Settings > Connections > Connectors (`connector_oauth`, off; not taken from an imported configuration). Tokens are stored encrypted in `connectors.json`, never sent to the browser, and sent only to the connector's address.

Guards: the return route (`GET /api/connectors/oauth/callback`) has no session because the sign-in cookie is SameSite=Strict; it checks a single-use state (ten minutes), a cookie of its own that ties the return to the browser that started, and that the starter is still an admin. Every address the outside server names must be https (http only for a connector on the controller itself), is fetched without redirects and with a size limit, through a dialer that refuses addresses further inside the network than the connector is (link-local always). Issuer and resource are checked; PKCE support is required. Code: `connectors_oauth.go`, `mcp_client.go` (bearer and one renewal after a 401), `connectors.go`, `web/connectors.js`. See `docs/chat-and-api.md`.

Not built: a sign-in per person (Everyone uses the admin's), step-up scopes, client ID metadata documents, token revocation at the service on Sign out. Untested: real hosted MCP servers and sign-in services, a controller behind a reverse proxy, Firefox and Safari, the real cluster.
