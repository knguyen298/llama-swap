## v279-combined (Dec 4, 2026)

Fork build of upstream v279 at `8c8589e` with `feat/ui-auth` and
`feat/activity-speed-histogram` rebased on it.

- **The UI door refuses cross-site links to its handlers.** A request that
  carries a browser Basic login and that another site started gets a 403. The
  check also runs under `/ui/`, where this build serves every handler. A cookie
  login, such as Authelia, is unchanged.
- **The peer catalog works in the web UI.** `GET /api/peers` and
  `POST /api/peers/{peer}/refresh` work at both doors.
- **The nginx example covers both doors.** The streaming rules match paths with
  and without the `/ui/` prefix.
- **The activity page plots speed in log buckets.** Prefill and generation
  rates use the same bucketed chart. The old histogram fields stay in the API
  for older clients.

Everything in v278-combined carries forward.

From upstream v279:

- The vLLM prefill rate uses time to first token without subtracting queue
  time.
- The Performance page shows GPU power limits next to current draw.
- Peer models no longer report a status that only local processes have.
- Several metrics and reliability fixes are included.
