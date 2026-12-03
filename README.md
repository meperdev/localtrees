# devstack

Ruteo local por hostname para worktrees en paralelo.

Un binario Go, sin runtime. El daemon mantiene una tabla de rutas y proxya por
`Host`; los puertos backend son internos y efímeros.

```
http://meperpos.localhost:7080        -> el servicio "open" del proyecto
http://api.meperpos.localhost:7080    -> el servicio api
http://fix-login.meperpos.localhost:7080      -> el worktree fix-login
```

`*.localhost` resuelve a loopback en Chrome, Firefox y Safari sin tocar DNS ni
`/etc/hosts`.

## Build

```
CGO_ENABLED=0 go build -ldflags="-s -w" -o bin/devstack ./cmd/devstack
```

## Uso

```
devstack routes            # tabla de rutas de ~/.config/devstack
devstack routes --json     # para un widget de barra
devstack serve --port 7080 # proxy
```

Lee los mismos `~/.config/devstack/*.json` que el CLI bash. No migra nada.

## Alcance

Esto es ruteo y procesos. **No** hace namespacing de datos, ni snapshots de DB,
ni interfaz gráfica.

## Estado

- [x] Router por hostname con passthrough de WebSocket (HMR)
- [x] Lectura compatible de la config existente
- [x] `serve` + `routes`
- [ ] Supervisor de procesos y allocator de puertos
- [ ] Resolución de worktree por cwd
- [ ] MCP stdio
- [ ] `open` + widget

Detalle y evidencia: `odd/tasks/core-router.md`.
