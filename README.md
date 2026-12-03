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
make build          # bin/devstack
make cap            # build + setcap (necesario para :80)
make check          # vet + tests
```

`make cap` no es opcional si querés el puerto 80: cada `go build` pierde la
capability. El binario no se instala sobre `~/.local/bin/devstack` todavía
(ver Pendiente).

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

## Docker

Los servicios con `compose` se levantan como un proyecto compose aislado
(`devstack-<proyecto>`): sin `container_name` fijo, con el puerto declarado en
devstack y con volúmenes y redes propios. Dos proyectos no comparten nada por
accidente.

La base de datos es **del proyecto, no del worktree**: dos worktrees comparten
la misma. `down` en un worktree no la baja si otro la está usando, y siempre
conserva el volumen — `down` apaga, no borra datos.

Si el socket de docker no te deja, devstack usa `sudo -n docker` y nunca abre un
diálogo: un daemon sin terminal no puede pedir contraseña. Si tampoco hay `sudo
-n`, lo dice en vez de colgarse.

## Tareas

```
devstack tasks             # lista las declaradas
devstack task seed         # corre, levantando sus `needs`
```

`needs` se levanta antes (procesos o docker). El comando corre con `bash -lc`
en el directorio del worktree y el código de salida se propaga, así que
`devstack task migrate || exit` funciona como esperás.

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
- [x] Servicios docker con compose aislado por proyecto
- [x] Tareas declaradas con `needs` y código de salida

## Pendiente (handoff)

Esto **todavía no reemplaza** al CLI bash en `~/.local/bin/devstack`. No lo
instales encima hasta cerrar estos puntos:

1. **Corrida real**: solo se probó contra repos sintéticos (python server +
   postgres local). Falta MeperPOS (Nest + Prisma + Next) para ver si el
   backend levanta con el puerto inyectado y su `.env`.
2. **Huérfanos**: si el daemon muere, los procesos hijos sobreviven y el
   próximo daemon no los conoce (no hay pidfiles persistidos).
3. **Health en `up`**: devuelve `starting` sin esperar; un `up && curl` puede
   fallar.
4. **Autostart**: no hay unit de systemd; el daemon no sobrevive el reboot.
5. **Plataforma**: solo Linux (`setcap`, `SysProcAttr`).

El punto 1 es el que revela sorpresas y el que falta para confiar en el
reemplazo.

Detalle y evidencia: `odd/tasks/core-router.md`.
