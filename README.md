<p align="center"><img src="docs/localtrees.svg" width="96" alt="LocalTrees"></p>

# LocalTrees

Ruteo local por hostname para worktrees en paralelo. Un binario Go, sin runtime:
el daemon mantiene la tabla de rutas, asigna los puertos y supervisa los
procesos; la CLI y el MCP son clientes del mismo core.

```
http://meperpos.localhost            -> el servicio "open" del worktree base
http://api.meperpos.localhost        -> el servicio api
http://fix-login.meperpos.localhost  -> el worktree fix/login
```

`*.localhost` resuelve a loopback en Chrome, Firefox y Safari sin tocar DNS ni
`/etc/hosts`. Los puertos son internos: la identidad pública es el hostname.

## Quick start

```
make build          # bin/localtrees
make cap            # build + setcap (necesario para :80)
./bin/localtrees up
./bin/localtrees url
```

`make cap` no es opcional si querés el puerto 80: cada `go build` pierde la
capability. Si no querés el cap, usá `--port 7080`.

Sin `--path`, todo se resuelve por el cwd: el worktree donde está parado el
agente es el worktree que se levanta.

## MCP

El MCP es la interfaz principal para agentes. Transporte stdio, JSON-RPC 2.0,
sin red ni autenticación: funciona igual en OpenCode, Claude Code, Codex y Pi.
`localtrees mcp-config` imprime el snippet con la ruta absoluta del binario.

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

El `initialize` incluye el contrato corto (`instructions`) y el server se
identifica como `localtrees` / `LocalTrees`. `localtrees_guide` sirve la guía
completa sin necesitar el daemon.

| Tool | Para qué |
| --- | --- |
| `localtrees_guide` | Guía operativa completa: secuencias, config, errores y límites. |
| `localtrees_resolve` | Proyecto, worktree, servicios y tareas del cwd. |
| `localtrees_up` | Levanta el stack y publica sus hostnames. Idempotente. |
| `localtrees_down` | Baja el stack sin tocar procesos ajenos. |
| `localtrees_status` | Estado por servicio: `up`, `starting`, `exited`, `down`, `external`. |
| `localtrees_logs` | Últimas líneas del log de un servicio. |
| `localtrees_url` | La URL pública del worktree o de un servicio. |
| `localtrees_task` | Corre una tarea declarada levantando sus `needs`. |
| `localtrees_routes` | Todos los hostnames que responden hoy. |

## CLI

```
localtrees up                 # levanta el stack del worktree donde estás
localtrees open               # levanta y abre la URL
localtrees url                # la URL de esta sesión
localtrees status             # estado por servicio
localtrees routes             # todas las rutas vivas
localtrees logs --service api
localtrees down
```

## Dashboard

El panel vive en el propio daemon:

```
http://localtrees.localhost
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
`plain`, `waybar` o `json`: el core no sabe qué barra tenés.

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
      "port": 3003, "open": true }
  ],
  "tasks": [
    { "id": "seed", "label": "Seed", "dir": "backend",
      "cmd": "npm run seed", "needs": ["db"] }
  ]
}
```

## Docker

Los servicios con `compose` se levantan como un proyecto compose aislado
(`localtrees-<proyecto>`): sin `container_name` fijo, con el puerto declarado en
LocalTrees y con volúmenes y redes propios. Dos proyectos no comparten nada por
accidente.

La base de datos es **del proyecto, no del worktree**: dos worktrees comparten
la misma. `down` en un worktree no la baja si otro la está usando, y siempre
conserva el volumen: `down` apaga, no borra datos.

Si el socket de docker no te deja, LocalTrees usa `sudo -n docker` y nunca abre
un diálogo: un daemon sin terminal no puede pedir contraseña. Si tampoco hay
`sudo -n`, lo dice en vez de colgarse.

## Tareas

```
localtrees tasks             # lista las declaradas
localtrees task seed         # corre, levantando sus needs
```

`needs` se levanta antes (procesos o docker). El comando corre con `bash -lc`
en el directorio del worktree y el código de salida se propaga, así que
`localtrees task migrate || exit` funciona como esperás. Las tareas
interactivas (por ejemplo `prisma migrate dev`) no funcionan sin TTY: usá el
comando no interactivo equivalente.

## Independencia de Omarchy

LocalTrees es un binario propio con su propia config y su propio runtime. No
es un plugin de Omarchy, no requiere Hyprland, waybar ni su ecosistema, y no
lee configuración de Omarchy. `bar` sigue existiendo como adaptador genérico
(`plain`, `waybar`, `json`) para cualquier barra, pero el core no depende de
ninguna.

## Migración desde `devstack`

- El CLI bash `devstack` en `~/.local/bin/devstack` queda intacto. LocalTrees es
  otro binario (`localtrees`), así que ya no compiten por el mismo nombre.
- Config: si `~/.config/localtrees` no existe, se lee `~/.config/devstack` sin
  migrar ni reescribir. Cuando quieras, copiá los JSON al directorio nuevo.
- Docker: el prefijo compose cambió a `localtrees-<proyecto>`. Los volúmenes
  `devstack-*` quedan intactos pero no se reutilizan; si necesitás esos datos,
  exportalos/importalos o mantené el stack viejo.
- MCP: el server y las tools ahora son `localtrees_*`; actualizá el snippet.

## Corrida real (MeperPOS)

Validado con el stack completo: `db`, `api` y `web` arriba, `/api/health`
respondiendo `{"status":"ok","database":"connected"}` a través del proxy, Next
sirviendo `<title>MeperPOS</title>`, MCP devolviendo
`http://meperpos.localhost` y `localtrees task seed` corriendo con su
`needs: db`.

Tres cosas que aparecieron y **son del proyecto, no de LocalTrees**:

1. **Puertos desalineados.** `backend/.env.development` usa la DB en :5432 y
   `PORT=3001`; la config declara :5434 y :3004. Con esa config la API apunta a
   una base que no está, o a la de otro proyecto.
2. **URL absoluta en el frontend.** `NEXT_PUBLIC_API_URL="http://localhost:3001/api"`
   queda compilada en el bundle. Con worktrees, todas las sesiones llaman al
   mismo puerto y el ruteo por hostname no puede arreglarlo: el navegador va
   directo, sin pasar por el proxy.
3. **`migrate` es interactivo.** La tarea usa `prisma migrate dev`, que pide
   confirmación; desde MCP (sin TTY) no puede.

El arreglo correcto para (2) es ruteo por path (`/api` en el host del proyecto)
más `NEXT_PUBLIC_API_URL=/api`. Es la próxima pieza del router, no del proyecto.

## Estado

- [x] Router por hostname con passthrough de WebSocket (HMR)
- [x] Lectura compatible de la config existente (canónica + fallback legacy)
- [x] Resolución de worktree por cwd (`git worktree list` + branch)
- [x] Allocator de puertos con leases persistentes
- [x] Supervisor de procesos por grupo
- [x] Daemon con API JSON sobre socket unix
- [x] CLI (`up`, `down`, `open`, `url`, `status`, `routes`, `logs`, `tasks`)
- [x] MCP stdio con contrato de `initialize` y guía estática
- [x] Dashboard embebido en `localtrees.localhost` con marca propia
- [x] `switch` con fzf y fallback numerado
- [x] `bar` como adaptador (plain/waybar/json)
- [x] Servicios docker con compose aislado por proyecto
- [x] Tareas declaradas con `needs` y código de salida
- [x] Corrida real de MeperPOS
- [x] Identidad LocalTrees y separación del plugin de Omarchy

## Pendiente (handoff)

1. **Huérfanos**: si el daemon muere, los procesos hijos sobreviven y el próximo
   daemon no los conoce (no hay pidfiles persistidos).
2. **Health en `up`**: devuelve `starting` sin esperar; un `up && curl` puede
   fallar.
3. **Autostart**: no hay unit de systemd; el daemon no sobrevive el reboot.
4. **Plataforma**: solo Linux (`setcap`, `SysProcAttr`).
5. **Ruteo por path**: falta `/api` en el host del proyecto para el frontend.
6. **Volúmenes docker**: los `devstack-*` no se reutilizan automáticamente con
   el prefijo `localtrees-*`; migración manual.
7. **Install**: no hay `make install`; el binario se instala a mano y no
   reemplaza al `devstack` bash.

Detalle y evidencia: `odd/tasks/localtrees-rebrand.md` y el histórico
`odd/tasks/core-router.md`.
