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
| T1 | S5 | inline | pending | renombre de módulo, `cmd/`, binario y tests |
| T2 | S3 | inline | pending | config/runtime/env + fallback legacy con test RED→GREEN |
| T3 | S4 | inline | pending | serverInfo, tools, instructions, guide, mcp-config |
| T4 | S2 | inline | pending | `docs/localtrees.svg`, dashboard y favicon |
| T5 | S1 | inline | pending | README nuevo + nota histórica en `core-router.md` |
| T6 | S1-S5 | verifier | pending | verificación independiente + `make check` |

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
