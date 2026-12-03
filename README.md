# devstack

Ruteo local por hostname para worktrees en paralelo.

Un binario Go, sin runtime. El daemon mantiene la tabla de rutas, asigna los
puertos y supervisa los procesos; la CLI y el MCP son clientes del mismo core.

```
http://meperpos.localhost            -> el servicio "open" del worktree base
http://api.meperpos.localhost        -> el servicio api
http://fix-login.meperpos.localhost  -> el worktree fix/login
```

`*.localhost` resuelve a loopback en Chrome, Firefox y Safari sin tocar DNS ni
`/etc/hosts`.

## Build

```
CGO_ENABLED=0 go build -ldflags="-s -w" -o bin/devstack ./cmd/devstack
sudo setcap cap_net_bind_service=+ep bin/devstack   # para escuchar en :80
```

## Uso

```
devstack up                 # levanta el stack del worktree donde estás
devstack open               # levanta y abre la URL
devstack url                # la URL de esta sesión
devstack status             # estado por servicio
devstack routes             # todas las rutas vivas
devstack down
devstack logs --service api
```

Sin `--path`, todo se resuelve por el cwd: el worktree donde está parado el
agente es el worktree que se levanta.

Puerto 80 por defecto; `--port 7080` si no querés el cap.

## Visual

El panel vive en el propio daemon:

```
http://devstack.localhost
```

Lista cada proyecto, cada worktree y cada servicio con su hostname, y permite
abrir, levantar, bajar y ver logs desde el navegador. Un solo HTML embebido:
sin CDN, sin fuentes remotas, sin build step. **No depende de Omarchy, waybar
ni de ningún display.**

```
devstack ui                      # abre el panel
devstack switch [--list] [--print]   # rota entre worktrees vivos
devstack bar --format waybar     # adaptador para tu barra
```

`switch` usa `fzf` si está; si no, lista numerada por stdin. `bar` emite
`plain`, `waybar` o `json`: el core no sabe qué barra tenés.

## MCP

```
{
  "mcp": {
    "devstack": {
      "type": "local",
      "command": ["/home/ubuntu/work/projects/devstack/bin/devstack", "mcp"],
      "enabled": true
    }
  }
}
```

`devstack mcp-config` imprime el snippet. Transporte stdio, JSON-RPC 2.0, sin
red ni autenticación: funciona igual en opencode, Claude Code, Codex y Pi.

Tools: `devstack_resolve`, `devstack_url`, `devstack_up`, `devstack_down`,
`devstack_status`, `devstack_logs`, `devstack_routes`.

## Alcance

Esto es ruteo y procesos. **No** hace namespacing de datos, ni snapshots de DB,
ni interfaz gráfica.

## Estado

- [x] Router por hostname con passthrough de WebSocket (HMR)
- [x] Lectura compatible de la config existente
- [x] Resolución de worktree por cwd (`git worktree list` + branch)
- [x] Allocator de puertos con leases persistentes
- [x] Supervisor de procesos por grupo
- [x] Daemon con API JSON sobre socket unix
- [x] CLI (`up`, `down`, `open`, `url`, `status`, `routes`, `logs`)
- [x] MCP stdio
- [x] Dashboard embebido en `devstack.localhost`
- [x] `switch` con fzf y fallback numerado
- [x] `bar` como adaptador (plain/waybar/json)
- [ ] Tareas declaradas (seed, migrate)

Detalle y evidencia: `odd/tasks/core-router.md`.
