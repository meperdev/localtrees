# devstackd — core de ruteo

> Nota histórica: este documento describe la etapa `devstackd`. El producto se
> renombró a LocalTrees en `odd/tasks/localtrees-rebrand.md`; los nombres de
> esta página quedan como registro.

Reescritura nativa de devstack: un binario Go sin runtime que rutea por hostname
cada worktree, con CLI y MCP sobre el mismo core.
Branch: `feat/router-core` · Delivery: `ask-on-risk` · Runner: `go test ./...`

## Specs

**S1 — Alcance: ruteo y procesos.**
El core rutea tráfico y supervisa procesos. Queda explícitamente fuera:
namespacing de datos, snapshots de DB, migraciones automáticas e interfaz
gráfica.
Quote: "solo ruteo y procesos" (L2).

**S2 — Un binario estático, sin runtime.**
`devstack` y el daemon son el mismo ejecutable Go, compilado con
`CGO_ENABLED=0`. No requiere bash, jq, node ni Python para arrancar.
Quote: "una herramienta ya como que desligada a Bash", "un core por detrás",
"darle rapidez nativa" (L1).

**S3 — Hostname estable por worktree; puertos efímeros e internos.**
Cada proyecto se publica como `<proyecto>.localhost` y cada servicio como
`<servicio>.<proyecto>.localhost`. Un worktree agrega su tag delante:
`<tag>.<proyecto>.localhost`. El puerto backend nunca es parte de la identidad
pública: el allocator lo asigna, el router lo oculta.
Quote: "rotar entre el localhost con un comando" (L1).

**S4 — WebSocket passthrough.**
El proxy debe reenviar el upgrade 101 sin bufferizar ni reescribir el
handshake. Sin esto no hay HMR de Vite ni de Next, y todo dev server parece
roto. (Derivado de S3, no pedido literalmente.)

**S5 — CLI y MCP comparten el core.**
CLI y MCP son clientes del mismo daemon por socket unix; ninguno reimplementa
resolución de proyecto ni ruteo. El MCP resuelve por cwd de la sesión, así el
agente no elige puerto.
Quote: "decirle a la idea que use el msp [MCP]" (L1).

**S6 — Compatibilidad de entrada.**
Lee `~/.config/devstack/*.json` tal como los escribe el CLI bash actual. Sin
migración manual y sin reescribir los archivos. Un proyecto roto no tumba al
daemon.

**S7 — MCP por stdio, un solo transporte.**
Servidor MCP JSON-RPC 2.0 por stdio, sin red ni puerto: el transporte que
opencode, Claude Code, Codex y Pi soportan sin plugins. Registro literal que
`gentle-ai sync` preserva.

**S8 — Puerto 80 por defecto.**
El proxy escucha en :80 para que la URL sea `http://<host>` sin puerto. Requiere
`setcap cap_net_bind_service=+ep` una sola vez; sin el cap, el daemon explica el
comando exacto y sugiere `--port 7080`.

**S9 — Panel visual agnóstico del escritorio.**
El dashboard se sirve desde el propio daemon en `http://devstack.localhost`, con
un solo HTML embebido, sin CDN, sin fuentes remotas, sin build step y con CSP
`default-src 'none'`. No depende de Omarchy, waybar, Hyprland ni de ningún
display: si hay un navegador, hay panel.
Quote: "piensa en lo visual fuera de Omarchy" (L13).

**S10 — `devstack switch` sin dependencias duras.**
Rota entre worktrees con URL usando `fzf` cuando existe, y una lista numerada
por stdin cuando no. Sin TTY y sin fzf falla explicando el camino
(`--list`). Nunca asume un selector gráfico.

**S11 — `bar` es adaptador, no requisito.**
`devstack bar --format plain|waybar|json` emite texto o JSON de barra. Cualquier
barra (waybar, polybar, i3blocks, la de Omarchy) lo consume; el core no sabe que
existen.

**S12 — Servicios docker aislados por proyecto.**
Un servicio con `compose` se levanta como proyecto compose propio
(`devstack-<proyecto>`): sin `container_name` fijo, con el puerto declarado
reescrito y con volúmenes y redes namespaced. La base de datos es del proyecto,
no del worktree: se comparte entre worktrees y `down` no la baja si otro
worktree todavía la usa.

**S13 — Tareas declaradas.**
`devstack task <id>` levanta sus `needs` y corre el comando con `bash -lc` en el
directorio del worktree, propagando el código de salida. `devstack tasks` las
lista y `devstack_resolve` las expone al agente.

## Tasks

| ID | Specs | Ruta | Estado | Evidencia |
|----|-------|------|--------|-----------|
| T1 | S2, S3, S4 | inline | done | `fe2cbf7` · WS test verde |
| T2 | S6 | inline | done | `fe2cbf7` · config tests |
| T3 | S3 | inline | done | derivación de hosts movida a `internal/daemon` (L9) |
| T4 | S5 | inline | done | `fe2cbf7` · `serve\|routes` |
| T5 | S1 | inline | done | `c4ff6fe` · allocator + supervisor + API |
| T6 | S3 | inline | done | `c4ff6fe` · `internal/worktree` |
| T7 | S5, S7 | inline | done | `internal/mcp` · `c4ff6fe` 
| T8 | S8 | inline | done | `c4ff6fe` · :80 con setcap |
| T9 | S9 | inline | done | `b2742b6` · dashboard en `devstack.localhost` |
| T10 | S10 | inline | done | `b2742b6` · switch con fzf y fallback |
| T11 | S11 | inline | done | `b2742b6` · bar --format |
| T12 | S12 | inline | done | `2dd12b7` · postgres real en :5434 |
| T13 | S13 | inline | done | `2dd12b7` · task + devstack_task |
| T14 | S1 | — | partial | devstack ok; bloqueado en `npm ci` de MeperPOS (L23) |

## Log

**L1** — pedido original, verbatim:

> Bueno, yo te voy a decir lo que tengo ganas de hacer con esto Me encantaría la
> idea de poder hacerlo una herramienta ya como que desligada a Bash, si se
> puede, o a sus tecnologías Quiero hacerla una herramienta que tenga un core
> por detrás La verdad no necesitamos interfaz gráfica, pero se puede hacer de
> igual forma centrámonos en darle rapidez nativa y de pronto si necesitamos un
> backend bueno, podríamos probar tecnologías como Roast y Go ok ahora si te
> explico que es lo que quiero con esa herramienta que puede funcionar como un
> MSP justamente y un CLI porque es importante que sea un MSP para que pueda
> tener todo el control de las sesiones como tal porque yo el principal
> problema que tengo es que tengo muchos worktrees de varias sesiones de
> agentes trabajando al mismo tiempo entonces tengo un worktree que me está
> ajustando a algo visual un worktree que me está ajustando a algo de seguridad
> un worktree que me está ajustando a algo de las ventas, etcétera pero yo
> quiero rápidamente poder rotar entre el localhost con un comando o un botón
> o simplemente decirle a la idea que use el msp o que sea algo automático pero
> que se note la diferencia y que sea pues automático

**L2** — alcance, verbatim: "solo ruteo y procesos".

**L3** — decisión: se descarta Rust. Go gana porque
`net/http/httputil.ReverseProxy` es stdlib, la supervisión de procesos es
natural y el binario estático satisface S2 sin toolchain en runtime.

**L4** — evidencia de arranque: Go no estaba instalado (ni Rust). Se instaló
Go 1.27.4 desde el tarball oficial en `/usr/local/go`.

**L5** — evidencia: `git worktree list` sobre los 9 repos dio exactamente un
worktree cada uno. El escenario de paralelismo todavía no existe en disco.

**L6** — decisión: se reescribe `Host` a `target.Host` en el proxy. Vite 5+
bloquea hosts desconocidos (`server.allowedHosts`). El host original queda en
`X-Forwarded-Host` y `X-Devstack-Host`.

**L7** — verificación T1-T4: `go vet` limpio, tests verdes, binario estático,
20 rutas sobre la config real, `curl -H "Host: meperpos.localhost"` devuelve el
backend :3003.

**L8** — decisión: los servicios con `cmd` son *managed* (puerto asignado por el
allocator); los servicios sin `cmd` son *external* y se rutean con su `url`
declarada. Un servicio sin URL no se rutea: publicar un hostname que nadie
atiende es peor que un 404.

**L9** — refactor: `internal/plan` se elimina. La derivación de hostnames vive
en `internal/daemon`, único lugar que conoce worktrees vivos. Dos fuentes de
verdad era el riesgo real, no el tamaño del paquete.

**L10** — bug encontrado y corregido: `d.Handler()` evaluaba la tabla una sola
vez al construir el `http.Server`, así que el proxy servía la tabla vacía del
arranque mientras `/api/routes` mostraba las rutas reales. Fix: resolver la
tabla por request. Regresión cubierta por
`TestHandlerSeesRoutesBuiltAfterConstruction`.

**L11** — verificación end-to-end: repo temporal con dos worktrees (`main` y
`fix/login`), ambos con `python3 -m http.server $PORT`. `devstack up` en cada
uno asignó :22022 y :21579, publicó `e2erepo.localhost` y
`fix-login.e2erepo.localhost`, y `curl -H Host:` devolvió "SOY MAIN" y
"SOY FIX-LOGIN" respectivamente. Pedido por IP sin Host: 404.

**L12** — verificación MCP: `initialize` → `tools/list` (7 tools) →
`devstack_url` desde el cwd del worktree `fix/login` devolvió
`http://fix-login.e2erepo.localhost`, sin que el cliente eligiera nada.

**L13** — restricción de producto, verbatim: "las dos y una cosa. Piensa en lo
visual fuera de Omarchy porque mi intencion es que esto se vuelva una
herramienta independiente".

**L14** — decisión de arquitectura visual: la superficie primaria es un
dashboard servido por el daemon en `devstack.localhost`, embebido con
`go:embed` (un solo binario, sin CDN, CSP `default-src 'none'`). La barra queda
como adaptador `devstack bar`, porque atar el visual a waybar/Omarchy sería
volver a la dependencia que el usuario quiere sacarse. `switch` no asume fzf:
lo usa si está, si no pide un número por stdin.

**L15** — verificación visual sin display: no hay navegador en esta máquina
(`XDG_SESSION_TYPE=tty`, sin xdg-open ni fzf), así que no afirmo haber visto el
render. Verificado por evidencia medible: HTML servido 200 con CSP correcta,
`/api/instances` devolviendo los dos worktrees, proxy intacto, tags balanceados
y contraste WCAG calculado (mínimo 4.82:1 en texto, 3.8→4.82 en el gris del
punto de estado). El detector de Impeccable devolvió vacío para HTML embebido;
no se toma como validación.

**L16** — verificación CLI: `switch --list` lista los dos worktrees con 1/1
servicios; sin TTY ni fzf falla con la instrucción correcta; `bar --format
waybar` emite `{"text":"dev 2","class":"up"}`.

**L17** — defecto encontrado al revisar el estado: el allocator siempre daba un
puerto aleatorio, así que un frontend cableado a `api:3004` se rompía aunque el
proxy funcionara. Ahora el puerto declarado gana si está libre y solo se mueve
el worktree que colisiona (`71b8063`). Verificado: base en :3000, worktree en
:22779.

**L19** — docker: se porta la semántica del CLI bash en vez de inventarla.
`docker compose config --format json` → elegir el servicio por `container` (o el
único) → borrar `container_name`, reescribir el primer puerto publicado al
declarado, namespacing de volúmenes y redes, y `compose -p devstack-<proyecto>`.
Verificado con `postgres:16-alpine`: contenedor `devstack-dk-postgres-1` en
`127.0.0.1:5434->5432`.

**L20** — decisión: la DB es del proyecto, no del worktree. `down` en un
worktree no baja docker si otro worktree del proyecto sigue vivo, y nunca usa
`down -v`: se conserva el volumen. Verificado con dos worktrees: bajar uno dejó
el contenedor, bajar el otro lo sacó.

**L21** — bug de operación encontrado: `ensureDaemon` reutilizaba cualquier
daemon que respondiera, aunque hubiera arrancado con otro `DEVDATA_CONFIG`. Te
resolvía contra el proyecto equivocado en silencio. Ahora `/api/health` publica
config, puerto y pid, y el CLI reinicia el daemon cuando no coinciden.

**L22** — dos fixes de UX de los que salieron de probar: la caché de estado
docker se invalidaba tarde (mostraba `down` después de un `up`, ahora se
invalida al cambiar); y el aviso "dejo docker arriba, X lo usa" se escribía en
el stderr del daemon; ahora viaja en la respuesta y lo imprime el CLI. Además,
una config sin proyectos dice eso en vez de "ningún proyecto contiene la ruta".

**L23** — corrida real contra MeperPOS: `db up :5434` (compose aislado,
`postgres:15-alpine`), `api exited :3004`, `web exited :3003`. Los procesos
arrancaron y murieron por `sh: 1: dotenv: not found` (no hay `node_modules`),
visible con `devstack logs --service api`. El puerto declarado se respetó
(`--port 3004`). No es una falla de devstack: falta `npm ci` en el repo. Ese
paso no se ejecutó porque instala dependencias en el proyecto del usuario sin
autorización explícita.

**L24** — fix de diagnóstico salido de L23: un servicio que arrancó y murió
mostraba `down`, indistinguible de "nunca lo intenté". Ahora conserva `exited`
y el log queda accesible. Los estados indexan todos los procesos, no solo los
vivos.

**L25** — corrida real completa (con `npm ci`, `prisma generate` y
`prisma migrate deploy` aplicados). Stack arriba: `db`, `api`, `web`;
`/api/health` → `{"status":"ok","database":"connected"}` por proxy; Next
sirviendo `<title>MeperPOS</title>`; MCP devolviendo
`http://meperpos.localhost`; `devstack task seed` con `needs: db` y exit 0.

**L26** — hallazgos que no son de devstack sino del proyecto, y que bloquean el
uso real: (a) `.env.development` apunta a DB :5432 y `PORT=3001` mientras la
config declara :5434 y :3004, así que la API conecta a la base equivocada o a
ninguna; (b) `NEXT_PUBLIC_API_URL` es una URL absoluta a :3001 compilada en el
bundle, y el ruteo por hostname no puede interceptar llamadas del navegador a
otro origen; (c) la tarea `migrate` usa `prisma migrate dev`, interactivo, que
no puede correr desde MCP sin TTY.

**L27** — implicación de diseño: para worktrees reales hace falta ruteo por path
en el host del proyecto (`/api` → servicio api) y que el frontend use una URL
relativa. Host-only no alcanza cuando el cliente llama a un puerto absoluto.

**L28** — documentación para agentes: el `initialize` no mandaba `instructions`,
así que un cliente nuevo solo veía nombres de tools. Ahora manda un contrato de
~2.7k (cuándo usar/no usar, secuencia de 3 llamadas, vocabulario de estados,
reglas duras, playbook de fallas) y `devstack_guide` sirve la guía larga de
~4.3k (casos de uso, config, tabla de errores, límites). La guía es estática y
responde sin daemon: si el setup está roto, se puede diagnosticar desde el
agente.

**L18** — cierre. Estado entregable: `make build` / `make cap` / `make check`,
sin target `install` a propósito. Pendientes que bloquean el reemplazo del CLI
bash: servicios docker (el `db` de MeperPOS no se levanta), tareas declaradas, y
una corrida real contra MeperPOS. Riesgos conocidos: huérfanos tras crash del
daemon, `up` sin espera de health, sin autostart, solo Linux. El binario no se
instala sobre `~/.local/bin/devstack` hasta cerrar esos puntos.
