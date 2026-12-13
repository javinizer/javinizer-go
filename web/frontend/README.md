# Javinizer web UI

The SvelteKit app uses the [Javinizer API](../../docs/07-api-reference.md). Run these commands from the repository root.

## Developing

Start the backend with `go run ./cmd/javinizer web`. In another terminal, install the frontend dependencies and run Vite:

```sh
(cd web/frontend && npm ci)
make web-dev
```

Open `http://localhost:5174`. [Vite](vite.config.ts) proxies API calls and `/ws/progress` to `localhost:8765`. If you change the backend port, adjust the proxy targets too.

## Testing

```sh
make web-test
(cd web/frontend && npm run check)
```

## Building

`make web-build` creates the static app in `web/frontend/build/`. Run `make web-preview` to preview the build. The [static adapter](svelte.config.js) uses `index.html` as the fallback for client-side routes.

Use `make build` to embed the UI in `bin/javinizer`. The [build wrapper](../../scripts/with_embedded_web.sh) stages the generated files in `web/dist/` for Go embedding. A plain `go build` from a clean checkout embeds the tracked placeholder instead.
