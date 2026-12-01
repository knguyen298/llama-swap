## v278-combined (Nov 30, 2026)

Fork build of upstream v278 at `c86d913` with `feat/ui-auth` and
`feat/activity-speed-histogram` merged, each rebased onto it.

- **The UI door refuses cross-site links to its handlers.** Upstream v277
  fixed GHSA-g4gp-qf3f-4x4w. A request that carries a browser Basic login and
  that another site started gets a 403. Upstream lets a link from another site
  into `/ui/` through, because upstream serves only web UI pages there. In this
  build `/ui/` also reaches every handler, so the UI door runs the check again
  with the `/ui` prefix removed.
  - A link from another site to `/ui/unload` or `/ui/upstream/<model>/` gets a
    403. A link to a web UI page still works.
  - The check also runs with `auth.ui: none`, for a proxy that passes a Basic
    login through. A cookie login, such as Authelia, is unchanged.
- **The peer catalog works in the web UI.** Upstream v276 added
  `GET /api/peers` and `POST /api/peers/{peer}/refresh`. Both are served at
  both doors.
- The README's nginx example has a `/ui/` block with buffering off. It says
  that a regex block or a separate block under `/ui/` skips a login that you
  put on the `/ui/` block.
- The log bucket speed charts carry over unchanged from `v272-combined`.

From upstream v273 to v278:

- The security fix for GHSA-g4gp-qf3f-4x4w (v277).
- A new performance monitoring backend and Performance page (v278).
- Peers can advertise their models from their own `/v1/models` (v276).
- The Models page has Local, Peers, Selectors and Profiles tabs (v276).
- A `fit` selector strategy routes each request to the target that is
  cheapest to run (v273).
- Chat and Help save conversations in IndexedDB (v274).
- Playground chat parameters are off by default and each can be turned on
  (v274, v275).
- Usage metrics for FastFlowLM, TensorFold and 1cat-vllm (v276, v278).
