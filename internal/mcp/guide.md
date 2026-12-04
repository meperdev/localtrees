# LocalTrees — guía operativa

Referencia que el agente lee cuando el contrato corto no alcanza. Todo lo de acá
se ejecuta con las tools del MCP; no hay comandos de shell que hagan falta.

## Modelo

```
http://<proyecto>.localhost                     worktree base
http://<tag>.<proyecto>.localhost               worktree con rama
http://<servicio>.<tag>.<proyecto>.localhost    servicio puntual
```

El tag sale de la rama: `fix/login` → `fix-login`. El proyecto sale del `dir` de
la config, y el worktree de `git worktree list`. Por eso dos checkouts del mismo
repo conviven sin que nadie elija puertos.

Cuando el puerto declarado en la config está libre, se respeta. Si otro worktree
lo tomó, ese worktree se mueve a uno libre. Si lo tiene un proceso ajeno,
localtrees no lo mata.

## Secuencias por intención

### Levantar y dar la URL
```
localtrees_resolve -> {"project":"meperpos","services":[{"id":"api","state":"down"}],"tasks":["seed","migrate"]}
localtrees_up      -> {"project":"meperpos","url":"http://meperpos.localhost","services":[{"id":"api","state":"starting","url":"http://api.meperpos.localhost"}]}
localtrees_url     -> "http://meperpos.localhost"
```

`localtrees_up` devuelve antes de que los procesos terminen de compilar. Si el
usuario pregunta "¿ya está?", `localtrees_status` es la respuesta; no vuelvas a
llamar `up`.

### Diagnosticar
```
localtrees_status -> {"project":"meperpos","services":[{"id":"api","state":"exited"}]}
localtrees_logs {service: "api"}      -> últimas 80 líneas
```
`exited` + log con `not found` = dependencia faltante. Es un problema del
proyecto, no de localtrees: decilo con el error exacto.

### Ver todo lo que corre en la máquina
```
localtrees_routes -> [{"host":"api.meperpos.localhost","project":"meperpos","service":"api"}]
```
Sirve para responder "¿qué tengo levantado?" entre proyectos, no solo el actual.

### Correr una tarea
```
localtrees_task {id: "seed"}
```
Levanta los `needs` antes. Devuelve `{exit, output}`. Si `exit != 0`, mostrale al
usuario el output; no lo resumas de más.
Las tareas interactivas (por ejemplo `prisma migrate dev`) no funcionan sin TTY:
usá el comando no interactivo equivalente.

### Otro worktree
Pasá `path` con el directorio de ese checkout. Sin `path` se usa el cwd de la
sesión, que normalmente ya es el correcto.

## Config

`~/.config/localtrees/<proyecto>.json`. Un archivo por proyecto. Si el
directorio canónico no existe todavía, LocalTrees lee `~/.config/devstack`
como compatibilidad de solo lectura: no migra ni reescribe nada.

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

- `cmd` → proceso supervisado con puerto asignado.
- `compose` → contenedor docker en un proyecto compose aislado
  (`localtrees-<proyecto>`), sin `container_name` fijo, con volúmenes y redes
  propios.
- `open: true` → ese servicio es la URL principal del worktree.
- `{port}` en `cmd` o `health` se reemplaza por el puerto asignado.

No existe tool para declarar proyectos: si falta uno, se edita el JSON.

## Errores frecuentes

| Síntoma | Causa | Respuesta |
|---|---|---|
| `localtrees_url` → "no tiene URL" | nada levantado | `localtrees_up` |
| 502 en el hostname | proceso caído | `localtrees_status` + `localtrees_logs` |
| 404 "no hay ruta" | hostname inválido o sin stack | `localtrees_routes` |
| `exited` al instante | dependencias o compilación | leer el log, no reintentar |
| `starting` para siempre | health inalcanzable | revisar el log y la URL de health |
| "no hay proyectos declarados en …" | config vacía o `LOCALTREES_CONFIG`/`DEVDATA_CONFIG` distinto | revisar `~/.config/localtrees` |
| "reinicio el daemon" en stderr | el daemon tenía otra config | es automático, no requiere acción |

## Límites del sistema

- La base de datos es del proyecto, no del worktree: dos worktrees comparten una.
- `down` nunca borra volúmenes; la data sobrevive.
- Un solo daemon por máquina: es el dueño del puerto del proxy.
- Solo Linux (usa `setcap` y grupos de proceso).
- El dashboard (`http://localtrees.localhost`) es para el humano; el agente no lo
  necesita.
