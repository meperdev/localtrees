# LocalTrees — contrato para el agente

Controla los dev servers locales de este proyecto. Cada worktree se publica con
un hostname estable; los puertos son internos y efímeros.

## Cuándo usarlo

- El usuario pide levantar, abrir, ver o parar el stack local.
- Pregunta en qué URL está su worktree.
- Algo del stack no responde y hay que diagnosticar.
- Hay que correr una tarea declarada (seed, migrate, studio).

## Cuándo NO usarlo

- Para editar código, correr tests o instalar dependencias: no es un runner.
- Para un server efímero fuera de un proyecto declarado.

## Secuencia correcta (3 llamadas)

1. `localtrees_resolve` — proyecto, worktree, servicios y tareas. Sin argumentos
   usa el cwd de la sesión, que ya es el worktree correcto.
2. `localtrees_up` — idempotente: arranca lo que falte, no duplica.
3. `localtrees_url` — la URL para abrir o pasarle al usuario.

Nunca inventes un puerto ni se lo des al usuario. La identidad es el hostname.

## Vocabulario de estado

| estado | significado | acción del agente |
|---|---|---|
| `up` | responde | nada |
| `starting` | proceso vivo, health todavía no | esperar; si pasa de ~60s, `localtrees_logs` |
| `exited` | arrancó y murió | `localtrees_logs`: el error real está ahí |
| `down` | nunca se intentó | `localtrees_up` |
| `external` | servicio no gestionado con URL declarada | no levantarlo |
| `declared` | sin `cmd` ni URL | no hay nada que arrancar |

## Reglas duras

- **NUNCA** arranques `npm run dev`, `vite` o `next dev` a mano. localtrees pierde
  el rastro, `down` no lo baja y el puerto choca con otro worktree. Usá
  `localtrees_up`.
- **NUNCA** uses un puerto en la respuesta al usuario. `https://…localhost`, no
  `:3004`.
- **NUNCA** reintentes un servicio `exited` sin leer `localtrees_logs` primero.
- **NUNCA** pases a `localtrees_task` un comando inventado: solo ids que devolvió
  `localtrees_resolve`.
- Si `localtrees_url` devuelve "no tiene URL", la acción es `localtrees_up`, no
  adivinar ni abrir otro puerto.
- `localtrees_down` no borra volúmenes y deja la base arriba si otro worktree la
  usa. No lo "arregles" bajando docker a mano.

## Playbook de fallas

- **502 en el hostname** → el proceso no escucha: `localtrees_status` y
  `localtrees_logs`.
- **404 "no hay ruta"** → hostname mal escrito o nada levantado:
  `localtrees_routes`.
- **`exited`** → `localtrees_logs`; ahí está el error de compilación o la
  dependencia faltante.
- **`starting` eterno** → `localtrees_logs`; normalmente faltan dependencias
  (`npm ci`) o `prisma generate`.
- **Dos worktrees y una sola base** → es correcto: la DB es del proyecto. El
  aislamiento es de procesos y hostnames, no de datos.

Guía extendida con casos de uso, config y troubleshooting: `localtrees_guide`.
