# devstackd — core de ruteo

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
pública; el allocator lo asigna y el router lo oculta.
Quote: "rotar entre el localhost con un comando" (L1).

**S4 — WebSocket passthrough.**
El proxy debe reenviar el upgrade 101 sin bufferizar ni reescribir el
handshake. Sin esto no hay HMR de Vite ni de Next, y todo dev server parece
roto. (Derivado de S3, no pedido literalmente.)

**S5 — CLI y MCP comparten la tabla.**
`devstack routes` y el futuro MCP leen la misma tabla de rutas; el MCP resuelve
la URL por cwd de la sesión, así el agente no elige puerto.
Quote: "decirle a la idea que use el msp [MCP]" (L1).

**S6 — Compatibilidad de entrada.**
Lee `~/.config/devstack/*.json` tal como los escribe el CLI bash actual. Sin
migración manual y sin reescribir los archivos.

## Tasks

| ID | Specs | Ruta | Estado | Evidencia |
|----|-------|------|--------|-----------|
| T1 | S2, S3, S4 | inline | done | `internal/router` + tests, WS test verde |
| T2 | S6 | inline | done | `internal/config` + tests |
| T3 | S3 | inline | done | `internal/plan` + tests |
| T4 | S5 | inline | done | `cmd/devstack serve\|routes` |
| T5 | S1 | — | pending | supervisor de procesos + allocator de puertos |
| T6 | S3 | — | pending | resolver worktree por cwd (`git worktree list` + branch) |
| T7 | S5 | — | pending | MCP stdio |
| T8 | S5 | — | pending | `open` + widget de barra |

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

**L3** — decisión de diseño: se descarta Rust. Go gana porque
`net/http/httputil.ReverseProxy` es stdlib (el core del router son ~150 líneas),
la supervisión de procesos es natural y el binario estático satisface S2 sin
toolchain en runtime. Rust sólo ganaría si el costo por request importara, y
acá el tráfico es de desarrollo local.

**L4** — evidencia de arranque: Go no estaba instalado (ni Rust). Se instaló
Go 1.27.4 desde el tarball oficial en `/usr/local/go`, symlinks en
`/usr/local/bin`. Reversible, sin tocar paquetes del sistema.

**L5** — evidencia: `git worktree list` sobre los 9 repos dio exactamente un
worktree cada uno. El escenario de paralelismo todavía no existe en disco; el
ruteo se diseña igual porque no depende de cuántos worktrees haya.

**L6** — decisión: se reescribe `Host` a `target.Host` en el proxy. Vite 5+
bloquea hosts desconocidos (`server.allowedHosts`) y devolvería 403 con el
hostname público. El host original queda en `X-Forwarded-Host` y
`X-Devstack-Host`.

**L7** — verificación T1-T4: `go vet ./...` limpio, `go test ./...` verde
(incluye upgrade WebSocket real sobre TCP), binario estático de 11M,
`devstack routes` contra `~/.config/devstack` real produce 20 rutas de los 7
proyectos, y `curl -H "Host: meperpos.localhost"` devuelve el backend :3003.
