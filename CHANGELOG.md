# Changelog

## v0.5.3 - 2026-12-15

- Always verify UDP source IP against GPCM `GPPublicIP` in `setProfileID` before binding a session, evicting an existing session, or triggering `gpErrorCallback`; fix nil-pointer dereference in `heartbeat` when a session is absent; pass `buf[:n]` instead of the full 1024-byte buffer to `handleConnection`.
- Validate QR2 `ChallengeRequest` session ID and `gsseckey` response before marking a session authenticated.
- Fix unlocked `sender.setProfileID` race / double-unlock crash in `SendClientMessage`, add explicit `ok` return to `processClientMessage` so rejected packets are never transmitted, authenticate NATNEG cookie senders (same game), and restrict host-only DWC commands (`SC_CLOSE_CL`, `SC_CONN_BLOCK`, `NEW_PID_AID`, `SUSPEND_MATCH`) to the group host.
- Verify group host ownership in `processResvOK`, verify `login.ProfileID` ownership in `ProcessGPStatusUpdate`, and guard `ProcessMKWSelectRecord` under mutex for host-only updates.
- Track per-session / per-login NAT classes (`+natclass`), avoid penalizing healthy non-strict hosts on strict-NAT failures, and refuse `strict x strict` / `strict x moderate` reservations (with same-LAN exception and fail-open on unknown).
- Vendors wfc-common v0.9.3.

## v0.5.0 - 2026-11-05

- WFC_PROXY_LISTEN: the UDP socket also takes PROXY v2 framed datagrams from wfc-front and answers those players through it, so QR2 sees real public addresses and no longer drops Wii heartbeats as 'Public IP mismatch' (prds#149). Vendors wfc-common v0.9.0.

## v0.4.0 - 2026-11-05

- Link-first (prds#139): a login projection flagged `Unlinked` (a Wii on the DNS-exploit path that is not linked) is sent the payload exploit and nothing else; its session is dropped once the exploit is out and it is never listed. Refusals are summarised once a minute. Vendors wfc-common v0.8.0.

## v0.3.2 - 2026-11-03

- Internal `/internal/` polls are counted and summarised once a minute instead of logged per call (wfc-common v0.3.1).

## v0.3.1 - 2026-11-03

- Every qr2 message now logs one line to stderr, `qr2 cmd <name> -> <result> <ms>ms` (verb and result only, never payload values) (every UDP packet type, including heartbeat and keepalive). Internal HTTP logs as above through wfc-common v0.3.0 `httplog`.

## v0.3.0 - 2026-11-03

- The counted-session clock is kept in Postgres through rewards-emit v0.3.0 (`REWARDS_EMIT_DATABASE_URL`), restored on start and saved after every change, so a restart loses no half-served session and counts no player twice. Rewards events also queue in Postgres.

## v0.2.0

- Rewards: reports Mario Kart Wii (`kart_sessions.mkwii`) and Mario Kart DS (`kart_sessions.mkds`)
  online sessions. A player counts once, per group, after sharing a matchmaking group with at
  least one other player for `REWARDS_SESSION_MIN` (default 3m) without a break. The identity is
  the console user id (namespace `wfc`). Off unless `REWARDS_EVENTS_URL` and a key are set.
- `LoginInfo.UserID`, carried from the GPCM session projection and kept in the saved logins.
