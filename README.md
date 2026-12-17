# wappy-agent

Cliente de máquina de **wappy**: una central que recibe tus mensajes (WhatsApp, correo…) y los reparte a agentes
de código (Claude Code, Codex…) que corren en tus equipos. Este cliente va en **cada PC** (Windows, WSL, Linux, macOS):
se empareja con la central y entrega los mensajes a los agentes locales a través de [Orca](https://www.onorca.dev).

- **Solo conexiones salientes** (HTTPS, long-polling): no abre puertos, no necesita VPN.
- **Sin dependencias**: un binario estático de Go.
- La central decide a qué equipo mandar cada tarea; este cliente ejecuta `orca terminal send/read` en local y le informa
  qué agentes tiene vivos.

## Instalar

En la web de tu central: **Máquinas → Emparejar nueva máquina** (da un código de 10 minutos, un solo uso). Luego:

**Linux / WSL / macOS (Apple Silicon)**
```bash
curl -fsSL https://raw.githubusercontent.com/jvaldesbit/wappy-agent/main/install.sh | bash -s -- \
  --server https://TU-CENTRAL CODIGO NOMBRE
```
Descarga el binario del último release, **verifica su SHA-256**, empareja y deja un servicio systemd de usuario
(`systemctl --user status wappy-agent`). Para que siga activo sin sesión abierta: `sudo loginctl enable-linger $USER`.

**Windows (PowerShell, usuario normal)**
```powershell
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/jvaldesbit/wappy-agent/main/install.ps1))) `
  -Server https://TU-CENTRAL -Code CODIGO -Name MI-PC
```
Instala en `%LOCALAPPDATA%\wappy`, verifica el SHA-256 y crea la tarea programada `wappy-agent` (al iniciar sesión, con reinicio automático).
*(El instalador de Windows aún no está probado en una máquina Windows real.)*

**Requisitos**: `claude` y el MCP de Microsoft 365 configurado (para Teams) y/o `orca` en el PATH y acceso HTTPS a tu central. **Actualizar**: volver a ejecutar el instalador con un código nuevo.
**Desinstalar**: `systemctl --user disable --now wappy-agent; rm ~/.local/bin/wappy ~/.config/wappy/agent.json` (Windows: `Unregister-ScheduledTask wappy-agent` y borrar `%LOCALAPPDATA%\wappy`).

Los binarios están en [Releases](../../releases) con `SHA256SUMS`: linux amd64/arm64, windows amd64, macOS arm64. También se puede compilar: `go build` (Go ≥ 1.22) o `./build.sh vX.Y.Z`.

## Comandos
```
wappy agent --server https://central --pair CODIGO --name EQUIPO   # emparejar (una vez)
wappy agent                                                        # correr el cliente
wappy reply --dest ID [--from NOMBRE] "texto"                      # un agente contesta al dueño
wappy notify [--source X] "texto"                                  # aviso al dueño
wappy event  [--dest ID] [--source X] "texto"                      # despertar a un destino
```
La configuración (URL de la central y el token propio de este equipo) queda en `~/.config/wappy/agent.json` (`%AppData%\wappy\agent.json` en Windows), permisos 0600.

## Seguridad
- El token es **por máquina** y se puede revocar desde la central sin tocar los demás equipos.
- Emparejar exige `https://` (salvo `localhost` para pruebas).
- **Quien controle la central puede escribir en las terminales de tus agentes de este equipo**, y los agentes pueden actuar con tus credenciales:
  protege la central (contraseña fuerte, segunda capa como Cloudflare Access) y mantén las acciones externas tras aprobación humana.
- Los instaladores se ejecutan con `curl | bash`: léelos antes (`install.sh`, `install.ps1` son cortos).

## Protocolo (para implementar una central compatible)
Todas las rutas bajo `https://central/api/agent/`; autenticación `Authorization: Bearer <token de máquina>` salvo `pair`.

| Ruta | Descripción |
|---|---|
| `POST /pair` `{code,name}` → `{token,machine}` | canjea el código de emparejamiento |
| `POST /hello` `{terminals:[{handle,title,agent,worktree,connected}]}` | inventario + latido, cada 15 s |
| `GET /poll` → `[{id,op,handle,text?,lines?}]` | long-poll (≤25 s); `op` = `send` \| `read` |
| `POST /result` `{id,ok,err?,text?}` | resultado de un trabajo |

`op` puede ser `send`/`read` (terminales de Orca) o `claude` (`text`=prompt, `tools`=herramientas MCP, `secs`): ejecuta `claude -p` en el equipo **solo con las herramientas `mcp__*` indicadas**; Bash, escritura de ficheros y web están siempre prohibidos. Así la central puede pedir «lee mi Teams» a la máquina que tiene el MCP de Microsoft 365 sin poder ejecutar comandos en ella.
Requiere `claude` en el PATH.
| `POST /reply` `{dest,from?,text}` · `POST /notify` · `POST /event` | del agente hacia el dueño (usados por `wappy reply/notify/event`) |

Licencia: MIT.


## Índice local y operación `recall` (opcional)

El cliente mantiene un índice de búsqueda local (SQLite FTS5) de las sesiones de Claude Code (`~/.claude/projects`) y de las carpetas
`~/projects`, `~/Documents` y `~/Downloads`. Antes de indexar se redactan credenciales y se excluyen archivos con nombres sensibles
(`.env`, `*credential*`, `*.pem`…). `wappy-agent index` lo actualiza; el servicio lo hace cada 30 minutos.

La central solo puede **buscar**: la operación `{"op":"recall","text":"consulta"}` devuelve hasta 8 fragmentos
(`source`, `project`, `path`, `when`, `text`), nunca navega por el disco. La operación `claude` acepta además `model`
(alias o id de modelo); sin herramientas no carga ningún servidor MCP, y siempre se ejecuta con `--no-session-persistence`.
