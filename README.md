<p align="center"><img src="docs/localtrees.svg" width="96" alt="LocalTrees"></p>

<h1 align="center">LocalTrees</h1>

<p align="center">
  <a href="https://github.com/meperdev/localtrees/releases/latest"><img alt="release" src="https://img.shields.io/github/v/release/meperdev/localtrees?style=flat-square&label=release&labelColor=0f1a15&color=8ce0b0"></a>
  <a href="https://github.com/meperdev/localtrees/actions/workflows/ci.yml"><img alt="ci" src="https://img.shields.io/github/actions/workflow/status/meperdev/localtrees/ci.yml?style=flat-square&label=ci&labelColor=0f1a15&color=8ce0b0"></a>
  <img alt="platforms" src="https://img.shields.io/badge/platforms-linux%20%C2%B7%20macos%20%C2%B7%20wsl2-8ce0b0?style=flat-square&labelColor=0f1a15">
  <img alt="go" src="https://img.shields.io/badge/go-1.27-8ce0b0?style=flat-square&labelColor=0f1a15">
  <a href="https://github.com/meperdev/localtrees/stargazers"><img alt="stars" src="https://img.shields.io/github/stars/meperdev/localtrees?style=flat-square&label=stars&labelColor=0f1a15&color=8ce0b0"></a>
  <a href="https://github.com/meperdev/localtrees/commits/main"><img alt="last commit" src="https://img.shields.io/github/last-commit/meperdev/localtrees?style=flat-square&label=last%20commit&labelColor=0f1a15&color=8ce0b0"></a>
</p>

<p align="center">
  <a href="#inicio-rápido">Inicio rápido</a> ·
  <a href="#mcp">MCP</a> ·
  <a href="#cli">CLI</a> ·
  <a href="#dashboard">Dashboard</a> ·
  <a href="#herdr-app">Herdr App</a> ·
  <a href="#config">Config</a> ·
  <a href="#docker">Docker</a> ·
  <a href="#tareas">Tareas</a> ·
  <a href="#migración-desde-devstack">Migración</a>
</p>

<p align="center"><b>Ruteo local por hostname para worktrees en paralelo.</b></p>

Un binario Go, sin runtime: el daemon mantiene la tabla de rutas, asigna los
puertos y supervisa los procesos; la CLI y el MCP son clientes del mismo core.

```
http://meperpos.localhost:7080            -> el servicio "open" del worktree base
http://api.meperpos.localhost:7080        -> el servicio api
http://fix-login.meperpos.localhost:7080  -> el worktree fix/login
http://meperpos.localhost:7080/api        -> ruta por path al servicio api
```

`*.localhost` resuelve a loopback en Chrome, Firefox y Safari sin tocar DNS ni
`/etc/hosts`. Los puertos internos no son parte de la identidad pública: la URL
sale siempre de `localtrees_url`.

## Inicio rápido

```
make build                        # bin/localtrees
make install PREFIX=$HOME/.local  # opcional; PREFIX default: $HOME/.local
localtrees doctor
localtrees up
localtrees url
```

`doctor` verifica el entorno sin arrancar el daemon. Sin `--path`, todo se
resuelve por el cwd: el worktree donde está parado el agente es el worktree que
se levanta.

## Puerto

El proxy escucha en `127.0.0.1` y en `[::1]`, puerto **7080** por defecto, sin
privilegios y sin `sudo`. La precedencia es:

```
--port  >  LOCALTREES_PORT  >  ~/.local/state/localtrees/settings.json  >  7080
```

```
localtrees config get port
localtrees config set port 80
```

El puerto 80 es opt-in. En Linux se habilita una sola vez con:

```
sudo sysctl -w net.ipv4.ip_unprivileged_port_start=80
```

Para que sobreviva al reinicio, agrega esa línea en
`/etc/sysctl.d/90-localtrees.conf`. LocalTrees nunca ejecuta `sudo`: `doctor`
solo imprime el comando exacto. `setcap` es una alternativa que se pierde en
cada `go build`; no es el camino recomendado.

## Autoarranque

```
localtrees service install     # systemd user en Linux, LaunchAgent en macOS
localtrees service status      # presencia de archivo + systemctl en Linux
localtrees service uninstall
```

Sin `--now`, el comando imprime las líneas de `systemctl` o `launchctl` y deja
la decisión en tus manos. Con `--now`, las ejecuta. `uninstall` deshabilita
antes de borrar el archivo, e informa explícitamente si el autoarranque no
estaba instalado.

## Doctor

```
localtrees doctor          # una línea por chequeo: ✓ ok, ! advertencia, ✗ falla
localtrees doctor --json   # el mismo informe como array
```

Revisa el directorio de config y sus problemas, el runtime y el largo del
socket, la identidad del daemon (pid, puerto, bind, arranque y listener IPv6),
el puerto resuelto y su origen, la resolución de `*.localhost`, la presencia de
docker, la plataforma (incluida la detección de WSL2) y la presencia del archivo
de autoarranque. Sale con código 1 si algún chequeo falla. Nunca arranca ni
reinicia el daemon.

## MCP

El MCP es la interfaz principal para agentes. Transporte stdio, JSON-RPC 2.0,
sin red ni autenticación: funciona igual en OpenCode, Claude Code, Codex y Pi.
El contrato está en inglés, los errores llevan un código estable y un `next`, y
las tareas largas devuelven un `job` para consultar. `localtrees mcp-config`
imprime el snippet con la ruta absoluta del binario.

```json
{
  "mcp": {
    "localtrees": {
      "type": "local",
      "command": ["/ruta/a/localtrees", "mcp"],
      "enabled": true
    }
  }
}
```

| Tool | Para qué |
| --- | --- |
| `localtrees_guide` | Guía operativa completa: secuencias, config, errores y límites. |
| `localtrees_resolve` | Proyecto, worktree, servicios y tareas del cwd. |
| `localtrees_up` | Levanta el stack y publica sus hostnames. Idempotente. |
| `localtrees_down` | Baja el stack sin tocar procesos ajenos. |
| `localtrees_status` | Estado por servicio: `up`, `starting`, `exited`, `down`, `external`. |
| `localtrees_logs` | Últimas líneas del log de un servicio, acotado por `max_bytes`. |
| `localtrees_url` | La URL pública del worktree o de un servicio. |
| `localtrees_task` | Corre una tarea declarada levantando sus `needs`; si sigue viva, devuelve un `job`. |
| `localtrees_routes` | Todos los hostnames que responden hoy, los problemas de config y la identidad del daemon. |

## CLI

```
localtrees up                 # levanta el stack del worktree donde estás
localtrees open               # levanta y abre la URL
localtrees url                # la URL de esta sesión
localtrees status             # estado por servicio
localtrees routes             # todas las rutas vivas
localtrees logs --service api
localtrees down
localtrees config get port
localtrees service install
localtrees doctor
```

`routes` muestra el host y el path juntos, con el puerto antes del path:

```
http://api.meperpos.localhost:7080            -> http://127.0.0.1:3004
http://meperpos.localhost:7080/api            -> http://127.0.0.1:3004
```

`status`, `resolve` y `routes` aceptan `--json` y emiten la misma proyección
que el MCP.

## Dashboard

El panel vive en el propio daemon:

```
http://localtrees.localhost:7080
```

Lista cada proyecto, cada worktree y cada servicio con su hostname, y permite
abrir, levantar, bajar y ver logs desde el navegador. Un solo HTML embebido:
sin CDN, sin fuentes remotas, sin build step, con CSP `default-src 'none'`.
La marca y el favicon son SVG propios.

```
localtrees ui
localtrees switch [--list] [--print]   # rota entre worktrees vivos
localtrees bar --format waybar          # adaptador para tu barra
```

`switch` usa `fzf` si está; si no, lista numerada por stdin. `bar` emite
`plain`, `waybar` o `json`: el core no sabe qué barra tienes.

## Herdr App

El mod [LocalTrees for Herdr](https://github.com/meperdev/herdr-localtrees)
lleva este panel a la app de escritorio [Herdr](https://herdr.dev): navegador
de worktrees agrupado por proyecto, estado y URLs de cada servicio, tareas como
jobs con salida en vivo y cancelación, logs de procesos y Docker Compose, y
acciones para levantar o bajar el stack y reparar directorios faltantes. Se
abre con `Alt+Shift+S`, desde la paleta (`LocalTrees`) o con el ícono del árbol
en la barra de estado.

![LocalTrees for Herdr](https://raw.githubusercontent.com/meperdev/herdr-localtrees/main/localtrees/preview.png)

Vive en su propio repo (`meperdev/herdr-localtrees`, topic `herdr-mod`) y es un
cliente externo de la API y la CLI de LocalTrees: no requiere cambios en este
repo. Necesitás Herdr App 0.1.15 o superior y `localtrees` en el `PATH` o en
`~/.local/bin/localtrees`.

```sh
curl -fsSL https://raw.githubusercontent.com/meperdev/herdr-localtrees/main/install.sh | sh
```

El instalador copia el mod, mergea sus teclas sin pisar las tuyas y agrega el
launcher a un layout personal con barra de estado; los layouts que vienen con
Herdr no se tocan. La guía completa, el contrato de UI y el desinstalador están
en el [README del mod](https://github.com/meperdev/herdr-localtrees) y en su
[`RECIPE.md`](https://github.com/meperdev/herdr-localtrees/blob/main/localtrees/RECIPE.md).

## Config

`~/.config/localtrees/<proyecto>.json`, un archivo por proyecto. Si el
directorio canónico no existe, LocalTrees lee `~/.config/devstack` como
compatibilidad de solo lectura: no migra ni reescribe nada. `--config` y
`LOCALTREES_CONFIG` (o el histórico `DEVDATA_CONFIG`) permiten apuntar a otro
directorio.

```json
{
  "name": "MeperPOS",
  "dir": "/ruta/al/repo",
  "services": [
    { "id": "db", "type": "docker", "compose": "backend/docker-compose.yml",
      "container": "postgres-db", "port": 5434 },
    { "id": "api", "dir": "backend", "cmd": "npm run start:dev -- --port {port}",
      "port": 3004, "health": "http://localhost:{port}/api/health" },
    { "id": "web", "dir": "frontend", "cmd": "npm run dev -- --port {port}",
      "port": 3003, "open": true,
      "routes": [{ "path": "/api", "service": "api" }] }
  ],
  "tasks": [
    { "id": "seed", "label": "Seed", "dir": "backend",
      "cmd": "npm run seed", "needs": ["db"] }
  ]
}
```

Las rutas por path se resuelven por el prefijo más largo y llegan al servicio
sin reescribir el path; `strip_prefix: true` lo recorta cuando el backend no lo
espera. Así un frontend que compila `NEXT_PUBLIC_API_URL=/api` pasa por el
mismo origen y por el proxy.

## Docker

Los servicios con `compose` se levantan como un proyecto compose aislado
(`localtrees-<proyecto>`): sin `container_name` fijo, con el puerto declarado en
LocalTrees y con volúmenes y redes propios. Dos proyectos no comparten nada por
accidente.

Los puertos publicados se atan a `127.0.0.1` a propósito: una base de datos de
desarrollo no queda expuesta a la LAN. Para exponerla, declara una IP de host
explícita en el compose.

La base de datos es **del proyecto, no del worktree**: dos worktrees comparten
la misma. `down` en un worktree no la baja si otro la está usando, y siempre
conserva el volumen: `down` apaga, no borra datos.

En Linux, si el socket de docker no deja, LocalTrees usa `sudo -n docker` y
nunca abre un diálogo: un daemon sin terminal no puede pedir contraseña. Si
tampoco hay `sudo -n`, lo dice en vez de colgarse. En macOS no usa `sudo`.

## Tareas

```
localtrees tasks             # lista las declaradas
localtrees task seed         # corre, levantando sus needs
```

`needs` se levanta antes (procesos o docker). El comando corre con `bash -lc`
en el directorio del worktree y el código de salida se propaga, así que
`localtrees task migrate || exit` funciona como esperas. Las tareas
interactivas (por ejemplo `prisma migrate dev`) no funcionan sin TTY: usa el
comando no interactivo equivalente.

## Plataformas

- **Linux:** soportado. Procesos por grupo, socket unix y autoarranque systemd
  de usuario.
- **macOS:** el binario compila (`GOOS=darwin`) y el socket vive en `$TMPDIR`.
  El soporte nativo está en progreso: la adopción de procesos tras un reinicio
  necesita una fuente de start time en macOS.
- **Windows:** solo a través de **WSL2**. El proxy corre dentro de Linux y el
  reenvío de `localhost` de WSL lleva el tráfico de los navegadores de Windows.
  Chrome, Edge y Firefox resuelven `*.localhost` por su cuenta; el puerto debe
  estar libre del lado de Windows. Windows nativo queda fuera de alcance.

## Independencia de Omarchy

LocalTrees es un binario propio con su propia config y su propio runtime. No
es un plugin de Omarchy, no requiere Hyprland, waybar ni su ecosistema, y no
lee configuración de Omarchy. `bar` sigue existiendo como adaptador genérico
(`plain`, `waybar`, `json`) para cualquier barra, pero el core no depende de
ninguna.

## Migración desde `devstack`

- El CLI bash `devstack` en `~/.local/bin/devstack` queda intacto. LocalTrees
  es otro binario (`localtrees`), así que ya no compiten por el mismo nombre.
- Config: si `~/.config/localtrees` no existe, se lee `~/.config/devstack` sin
  migrar ni reescribir. Cuando quieras, copia los JSON al directorio nuevo.
- Docker: el prefijo compose cambió a `localtrees-<proyecto>`. Los volúmenes
  `devstack-*` quedan intactos pero no se reutilizan; `migrate-volumes` los
  copia a los nombres nuevos (ver abajo).
- MCP: el servidor y las tools son `localtrees_*`; actualiza el snippet.

### Migrar volúmenes de devstack

```
localtrees migrate-volumes --from devstack            # simulación, es el default
localtrees migrate-volumes --from devstack --apply    # copia
```

La simulación lista cada volumen legado, su nombre nuevo y los comandos exactos
que correría `--apply`. La copia crea el volumen destino y lo llena con
`cp -a`, montando el origen como `:ro`: **el origen nunca se borra ni se
modifica**, y un destino que ya existe se omite. Si una copia falla, se borra el
destino que esa corrida acababa de crear (nunca uno previo): reintentar vuelve a
planear el par. Si ese borrado también falla, el error dice el `docker volume rm`
exacto para limpiarlo. `--apply` se niega a empezar si algún contenedor usa el
origen o el destino, **aunque esté detenido**, así que bajá antes los stacks
(`localtrees down --all` y el `docker compose down` del proyecto viejo).
`--project ID` limita la migración a un proyecto y `--image` elige la imagen
efímera (default `alpine:3`). Es solo CLI, nunca se expone por MCP.

## Estado

- [x] Router por hostname con passthrough de WebSocket (HMR)
- [x] Lectura compatible de la config existente (canónica + fallback legacy)
- [x] Resolución de worktree por cwd (`git worktree list` + branch)
- [x] Allocator de puertos con leases persistentes
- [x] Supervisor de procesos por grupo y adopción tras reinicio
- [x] Daemon con API JSON sobre socket unix
- [x] CLI (`up`, `down`, `open`, `url`, `status`, `routes`, `logs`, `tasks`, `doctor`)
- [x] MCP stdio con contrato en inglés, errores codificados y jobs
- [x] Dashboard embebido en `localtrees.localhost` con marca propia
- [x] `switch` con fzf y fallback numerado
- [x] `bar` como adaptador (plain/waybar/json)
- [x] Servicios docker con compose aislado y puertos en `127.0.0.1`
- [x] Migración de volúmenes `devstack-*` (`migrate-volumes`)
- [x] Tareas declaradas con `needs`, jobs y código de salida
- [x] Rutas por path (`/api` en el host del proyecto)
- [x] Autoarranque de usuario (systemd / LaunchAgent), `make install` y `doctor`
- [x] Puerto 7080 por defecto, settings persistidos y listener `[::1]`
- [x] Corrida real de MeperPOS
- [x] Identidad LocalTrees y separación del plugin de Omarchy

### Pendiente

1. **macOS nativo:** la adopción tras un reinicio necesita una fuente de start
   time en macOS; hoy el binario compila y corre, pero no adopta hijos.

El hardening U1–U11 (locks y generación, auth de mutaciones, jobs, validación
de config, contrato MCP, adopción, health con wait, docker con timeouts, rutas
por path, autoarranque/plataformas y puerto 7080) está resuelto en esta rama.
Detalle y evidencia: `odd/tasks/localtrees-review-plan.md`.
