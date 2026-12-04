# LocalTrees — rebrand y separación del plugin de Omarchy

Reescribir la identidad del proyecto: LocalTrees como producto propio, con MCP
de primera clase, imagen nueva y sin dependencia del plugin de Omarchy.
Branch: `feat/localtrees-rebrand` · Delivery: `ask-on-risk` · Runner: `go test ./...`

## Specs

**S1 — El repo queda al día.**
El README y la documentación reflejan el estado real: 9 tools MCP, tareas
declaradas, corrida real de MeperPOS, límites vigentes y el handoff. Sin
afirmaciones viejas ni contradicciones.
Quote: "mira si falta actualizar al del repo".

**S2 — Imagen propia.**
LocalTrees tiene una marca visual propia: un SVG versionado en el repo,
usado en el README y en el dashboard (`localtrees.localhost`) como marca y
favicon. Sin CDN ni assets remotos.
Quote: "le cambiaras la imagen".

**S3 — Desligado del plugin de Omarchy.**
El binario, la config y el runtime dejan de compartir identidad con el plugin
bash de Omarchy. Config canónica `~/.config/localtrees`; se lee la vieja
`~/.config/devstack` solo como fallback de compatibilidad, sin migrar ni
reescribir archivos. El `bar` sigue siendo un adaptador genérico, no un
requisito de Omarchy/waybar. El CLI bash `devstack` queda intacto.
Quote: "lo desligaras de plugin de omarchy".

**S4 — Identidad MCP completa.**
El MCP es una interfaz de primera clase: `serverInfo.name=localtrees`,
`title=LocalTrees`, tools `localtrees_*`, contrato de `initialize`, guía
estática y snippet de `localtrees mcp-config`. El README documenta el MCP antes
que la CLI.
Quote: "le daras total identidad de MCP".

**S5 — Renombre a LocalTrees.**
Módulo Go `localtrees`, binario `bin/localtrees`, CLI `localtrees`, dashboard
`localtrees.localhost`, socket/runtime `localtrees`, prefijo compose
`localtrees-<proyecto>`. No queda `devstack` visible al usuario, salvo notas de
migración y documentos ODD históricos.
Quote: "lo podemos re nombrar algo como \"LocalTrees\"".

## Tasks

| ID | Specs | Ruta | Estado | Evidencia |
|----|-------|------|--------|-----------|
| T1 | S5 | inline | done | `d51a2f6` · módulo, `cmd/localtrees`, `bin/localtrees`, tests |
| T2 | S3 | inline | done | `d51a2f6` · config/runtime/env + fallback legacy (RED→GREEN) |
| T3 | S4 | inline | done | `d51a2f6` · serverInfo, 9 tools, instructions, guide, mcp-config |
| T4 | S2 | inline | done | `d51a2f6` · `docs/localtrees.svg`, dashboard y favicon |
| T5 | S1 | inline | done | `d51a2f6` · README nuevo + nota histórica en `core-router.md` |
| T6 | S1-S5 | verifier | done | all MET, 0 blockers; probes durables en `2b55e0e` |

## Log

**L1 — Pedido original (2026-12-03).**
> Listo te tengo una tarea, mira si falta actualizar al del repo y le cambiaras
> la imagen, lo desligaras de plugin de omarchy y le daras total identidad de
> MCP tambien lo podemos re nombrar algo como "LocalTrees" jaja

**D1 — Nombre.** Se usa `LocalTrees` como nombre visible y `localtrees` como
slug técnico (binario, módulo, config, host, prefijo compose, tools MCP).

**D2 — Config.** `~/.config/localtrees` es la canónica. Si no existe, se lee
`~/.config/devstack` como compatibilidad de solo lectura. `LOCALTREES_CONFIG`
es el override; `DEVDATA_CONFIG` se sigue aceptando como histórico.

**D3 — Docker.** El prefijo cambia a `localtrees-<proyecto>`. Los volúmenes
viejos `devstack-*` no se reutilizan; quedan intactos y se documenta la
migración manual.

**D4 — Directorio del repo.** La carpeta de trabajo sigue siendo
`projects/devstack`; el renombre es de producto, no del checkout.

**D5 — Alcance.** No se renombra el CLI bash `devstack` ni se toca la config
que usa. No se agregan features nuevas (systemd, pidfiles, health wait).

**D6 — Header interno.** `X-Devstack-Host` se mantiene: es un contrato hacia
backends, no identidad de usuario. Renombrarlo es expansión de alcance y puede
romper consumidores que ya lo leen.

**D7 — Review nativa.** Lineage `review-afb5405f90c1b27d` con tres lenses
(risk, readability, reliability): aprobada y acknowledgeada, authority burned.
Los findings quedaron advisory y no bloqueantes. `R3-favicon-csp` es falso
positivo: `internal/ui/ui.go` ya declara `img-src data:`.

**D8 — Probes durables.** Los probes del verificador se agregaron en `2b55e0e`:
exact 9 tools, headings del contrato y CSP/favicon.

**D9 — Entrega.** Commits locales en `feat/localtrees-rebrand`; sin push ni PR
(decisión del usuario). Assessment: `d51a2f6` high/reviewed; `2b55e0e`
medium/under_budget.

## Verificación

**V1 — Verificación independiente (2026-12-04).**

- `make check` → exit 0, vet + 11 paquetes `ok`.
- `make build` → `bin/localtrees`.
- `./bin/localtrees version` → `localtrees 0.2.0-dev`.
- MCP handshake → `name=localtrees`, `title=LocalTrees`, exactamente 9 tools
  `localtrees_*`, instructions `# LocalTrees — contrato para el agente`.
- `go test -run TestConfigDir -count=1` → 4/4 PASS; con el binario real:
  solo-devstack→devstack, ambos→localtrees, solo-localtrees→localtrees,
  ninguno→localtrees; `LOCALTREES_CONFIG` y `DEVDATA_CONFIG` respetados.
- Dashboard en `:7099` con `Host: localtrees.localhost` → 200, CSP con
  `img-src data:`, título/marca/favicon presentes.
- Baseline `c769fcc` → `serverInfo.name=devstack` y 9 tools `devstack_*`:
  confirma que el rebrand solo renombró, no cambió la superficie.
- `git status` antes==después (solo `.atl/` preexistente); el daemon viejo en
  `:80` quedó intacto.

**Veredictos:** S1-S5 MET. Blockers: ninguno. Advisories: `X-Devstack-Host`
(D6) y `R3-favicon-csp` (falso positivo). Los probes durables del verificador
quedaron en `2b55e0e`.
