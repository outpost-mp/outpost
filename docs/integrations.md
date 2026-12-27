# Integration recipes

Short recipes for wiring Outpost into tools people already run: Open WebUI, LiteLLM, n8n, Home Assistant, Hermes Agent and OpenClaw, and for using MCP servers that run as a local program. They use only what Outpost already has: the OpenAI-compatible API, the Ollama API, saved-task run addresses and the notification webhook (see [Chat, the API and cloud planners](chat-and-api.md) and [Operations](operations.md#notifications)). Nothing here needs a change on the cluster.

**Before you start.**
- Make an API token under Settings → Security and tokens → API tokens. **Chat only** is right for anything that just asks a model questions; use **Run saved tasks** for a script that starts a saved task. Make one token per tool, so you can revoke one without touching the others.
- The examples use `https://192.0.2.10:8443` for the controller and `<token>` for the token. Replace them with your own.
- The controller's certificate is self-signed unless you installed your own. Tools running in Docker or on another machine must trust it, or be told to skip verification for this one host. Each recipe says where. Installing your own certificate is the cleaner fix ([Sign-in security](operations.md#sign-in-security-api-tokens-certificate-and-backups)).
- Use model `auto` unless you want one model; `GET /v1/models` lists the names, and a library model that is not loaded yet is [loaded for the request](chat-and-api.md#models-by-name).

**Open WebUI, LiteLLM and n8n have not been tried against the real tools**; the other recipes say what was tried. The Outpost side of each recipe (the endpoints) is tested; the menus and settings names of the other programs are written from their documentation and may differ in your version.

## Open WebUI

Open WebUI talks to any OpenAI-compatible server.

1. Admin Settings → Connections → OpenAI API → add a connection.
2. URL `https://192.0.2.10:8443/v1`, key `<token>`.
3. Save. The model list should show `auto` and the loaded models.

If Open WebUI runs in Docker and refuses the certificate, mount your CA certificate into the container, or put the controller's certificate behind a name it trusts. Open WebUI's own web-search and document features stay separate from Outpost's.

## LiteLLM

Use LiteLLM when you want one gateway in front of Outpost and cloud models, with fallbacks.

```yaml
model_list:
  - model_name: outpost
    litellm_params:
      model: openai/auto            # "openai/" means: speak the OpenAI API to api_base
      api_base: https://192.0.2.10:8443/v1
      api_key: <token>
```

Self-signed certificate: set `ssl_verify: false` under `litellm_settings` for a test, or point the `SSL_CERT_FILE` environment variable at a bundle that contains the controller's certificate. A fallback list that names `outpost` first and a cloud model second keeps a request working when every node is busy (Outpost answers `503` after waiting 2 minutes for a free slot).

## n8n

Two ways, both without a community node.

- **AI nodes.** Add an *OpenAI Chat Model* credential: API key `<token>`, base URL `https://192.0.2.10:8443/v1`. Choose the model `auto` by typing it in (the model list may not load). Any AI Agent or Basic LLM Chain node can then use it.
- **Plain HTTP.** An *HTTP Request* node: POST `https://192.0.2.10:8443/v1/chat/completions`, header `Authorization: Bearer <token>`, JSON body `{"model":"auto","messages":[{"role":"user","content":"..."}]}`. Read `choices[0].message.content` from the answer.
- **Start a saved task** (a headless one, see [Tasks](using-tasks.md)) with an HTTP Request node: POST `https://192.0.2.10:8443/api/templates/<id>/run` with a **Run saved tasks** token, then poll `.../status` until it says `done` or `failed`.
- **Hear from Outpost.** Set the notification webhook (Settings → Display and alerts → Notifications) to an n8n *Webhook* node's production URL. Outpost posts JSON with `event`, `title`, `message`, `task_id`, `url` and `time`.

For a self-signed certificate, n8n's HTTP Request node has an *Ignore SSL Issues* option; the OpenAI credential has no such option, so for the AI nodes install a certificate n8n trusts (or set `NODE_EXTRA_CA_CERTS` for the n8n process).

## Home Assistant

Home Assistant runs wherever you already have it; Outpost does not install or host it. It can be connected both ways, and you can do either one alone:

- [Home Assistant thinks with your cluster's models](#home-assistant-uses-your-models): its voice and text assistant controls your devices, and the model runs on your nodes.
- [An Outpost chat controls your home](#an-outpost-chat-controls-your-home): "turn on the kitchen lights" in a chat.

It can also [hear from Outpost and start saved tasks](#notifications-and-saved-tasks).

**Tried on 2026-12-27** with Home Assistant 2026.12.3 in Docker with its demo devices, one Linux machine, a real llama.cpp and Qwen3.5 2B on 4 CPU cores. Both directions switched lights. **Not tried:** Home Assistant OS, real devices, voice (speech to text and back), a GPU, other models, or installing Additional CA from the Marketplace (its files were copied in by hand).

### Home Assistant uses your models

This uses Home Assistant's own **llama.cpp** integration (in Home Assistant 2026.8 or newer), which works with any OpenAI-compatible server.

**1. Load a model for tools with room to read.** On the **Nodes** page choose **Load model…**, pick a model that is trained for tools and set **Context size** to 16,384 or more. Home Assistant sends its instructions and a description of every action with each request: about 5,700 tokens with six demo lights, and more with more exposed devices.

**2. Give the controller a certificate Home Assistant accepts.** Home Assistant has no "ignore the certificate" switch, so it cannot connect to the certificate Outpost makes for itself. If your controller already has a publicly trusted certificate (for example from Let's Encrypt), skip this step. Otherwise make a small certificate authority of your own. On a machine with OpenSSL 3, with your controller's name and address in place of the examples:

```sh
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 3650 \
  -subj "/CN=Home CA" -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign" \
  -keyout home-ca.key -out home-ca.crt
openssl req -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj "/CN=outpost" \
  -addext "subjectAltName=DNS:controller.example.local,IP:192.0.2.10" \
  -addext "extendedKeyUsage=serverAuth" -addext "basicConstraints=CA:FALSE" \
  -keyout outpost.key -out outpost.csr
openssl x509 -req -in outpost.csr -CA home-ca.crt -CAkey home-ca.key -CAcreateserial \
  -days 825 -copy_extensions copy -out outpost.crt
```

- In Outpost, **Settings → Security and tokens → HTTPS certificate** (under Advanced): paste `outpost.crt` and `outpost.key`, then **Use this certificate**. Nodes take over the new one by themselves. It ends after 825 days; make and upload a new one before then with the last two commands.
- Keep `home-ca.key` somewhere safe. Anyone who has it can make certificates that Home Assistant will believe.
- In Home Assistant, install **Additional CA** ([hass-additional-ca](https://github.com/Athozs/hass-additional-ca), not part of Home Assistant; from the Marketplace in 2026.11 or newer, through HACS before that). Copy `home-ca.crt` to the folder `additional_ca` in your Home Assistant configuration folder, add this to `configuration.yaml` and restart:

  ```yaml
  additional_ca:
    home: home-ca.crt
  ```

  If the log then says the certificate is missing and Home Assistant needs to be restarted, restart once more.

Additional CA does not work with Outpost's own self-signed certificate: that is not a certificate authority, and Home Assistant leaves it out. A Home Assistant that you run in Docker yourself can instead be given the environment variable `REQUESTS_CA_BUNDLE`, pointing at a file with the usual public certificates followed by Outpost's (this was not tried).

**3. Make a token.** **Settings → Security and tokens**, name it `home-assistant`, choose **Chat only**.

**4. Add the integration.** In Home Assistant, **Settings → Devices & services → Add integration → llama.cpp**:

- URL: `https://192.0.2.10:8443/v1`
- API key: the token
- Model: type `auto:no-think`

**5. Choose what it may control** on Home Assistant's exposed entities page (under **Settings → Voice assistants**), and pick the new agent in your Assist pipeline.

**About `:no-think`.** Put `:no-think` after any model name and a thinking model answers without thinking first. On the test machine, thinking made one command take almost 2 minutes; without it commands took 6 to 55 seconds. Plain `auto` works too, and may choose better on harder requests.

### An Outpost chat controls your home

**1. In Home Assistant**, add the **Model Context Protocol Server** integration (**Settings → Devices & services → Add integration**), and expose the entities you want reachable.

**2. In Outpost**, **Settings → Connections → Connectors → Add a connector**:

- Address: `http://homeassistant.example.local:8123/api/mcp/assist` (your Home Assistant's address; use its IP address if the name is not found)
- Header name `Authorization`, header value `Bearer ` followed by a long-lived access token (in Home Assistant: your profile → **Security** → **Long-lived access tokens**)

Keep the `/assist` at the end. It offers device control only. Without it an administrator's token also offers tools that change Home Assistant's configuration, more than 40 in all, and a chat takes at most 40.

**Signing in instead of a token** also works, but only when Home Assistant's address is `https` (or Home Assistant runs on the controller itself). Switch on **OAuth sign-in** on the Connectors card, add the connector without a header, open **Client ID** under it, enter your Outpost address exactly as in your browser's address bar (for example `https://192.0.2.10:8443`), save and **Sign in**. It was tried with both programs on one machine over `http`.

**3. In a chat**, switch the connector on for that chat and ask. Each tool asks before it runs until you set it to **Always** in the connector's settings. Use a model on your nodes that is good with tools; a very small one may pick the wrong action or miss a room name.

Over `http` the token crosses your network readable. Use `https` for Home Assistant if the network is not one you trust.

### Notifications and saved tasks

Not tried with Home Assistant; the Outpost side is tested.

- **Notifications from Outpost.** Create an automation with a *Webhook* trigger, copy its URL, and paste it as Outpost's notification webhook. The payload fields (`event`, `title`, `message`, `task_id`, `url`) are available as `trigger.json`.
- **Start a saved task.** Add a `rest_command` that POSTs to `https://192.0.2.10:8443/api/templates/<id>/run` with the header `Authorization: Bearer <token>` (a **Run saved tasks** token). Set `verify_ssl: false` on the command if the certificate is self-signed.

## MCP servers that run as a program

Many MCP servers are not at a web address: their setup text starts a program, such as `npx some-mcp-server` or `uvx some-mcp-server`. Outpost's [connectors](chat-and-api.md#connectors-mcp-servers-in-chat) take an address, so either let Outpost [run the program on a Linux node](chat-and-api.md#programs-as-connectors), sealed off from that machine, or put a bridge in front of the program yourself. A bridge is the way for a program that needs your files or must remember things, and for a cluster without a node that can seal programs off. This recipe uses [Supergateway](https://github.com/supercorp-ai/supergateway) (MIT, needs Node.js).

**The program gets every right of the account that starts it:** your files, your network, your other programs. Run only servers you trust, on a machine without anything precious, and not on the controller, which holds the cluster's secrets. A separate virtual machine is best.

On the machine that will run the server (Linux or macOS):

```sh
openssl rand -hex 32 > ~/mcp-bridge.key && chmod 600 ~/mcp-bridge.key
npx -y supergateway@4.5.0 \
  --stdio "npx -y some-mcp-server@1.2.3" \
  --outputTransport streamableHttp \
  --host 192.0.2.20 --port 8931 \
  --apiKeyFile ~/mcp-bridge.key \
  --logLevel none
```

- **`--host`** is this machine's own address. Without it the bridge listens on every network the machine has.
- **`--apiKeyFile`** makes it ask for the key. Without a key anyone on your network can use the tools.
- **`--logLevel none`** matters: the default log writes out every question and answer.
- **Name an exact version** (`@1.2.3`). Without one, `npx` may start a newer version that nobody has looked at.
- A server that needs its own key reads it from the environment: set it in the same terminal first (`export SOME_API_KEY=…`), not in the command, which other accounts on the machine can see.
- `--tools name` (repeat it) offers only the tools you name.

Then, in Outpost: **Settings → Connections → Connectors → Add a connector**, address `http://192.0.2.20:8931/mcp`, header name `Authorization`, header value `Bearer ` followed by the key in the file. Each tool asks first until you set it otherwise.

**The connection is not encrypted** (Outpost shows a warning), so the key and everything the tools see cross your network readable. Keep it to a network you trust, let only the controller through the machine's firewall, or put a reverse proxy with a certificate in front.

By default the bridge starts the program again for every connection. A server that must remember something between calls needs `--stateful`. The bridge stops when the terminal closes; to keep it, run it as a service of your own.

**Tried on 2026-12-22** with Supergateway 4.5.0 and a small test server on one Linux machine: Outpost listed its tool with the right key and was refused with a wrong one. Not tried: `--stateful`, a tool call from a chat, two machines, macOS, Windows, and any published MCP server.

## Hermes Agent

[Hermes Agent](https://github.com/NousResearch/hermes-agent) (Nous Research) can run on your cluster's models: it runs on your own machine, and the thinking happens on your nodes.

**1. Load a model with at least 64K context.** Hermes refuses anything smaller, and most models in the library start with 4K to 32K. On the **Nodes** page choose **Load model…**, pick a model that is trained for tools, and set **Context size** to 65,536 or more. From a terminal:

```sh
outpost models load MODEL --node NODE --ctx 65536
```

A larger context needs more memory on the node; the Load dialog shows how much.

**2. Make a token.** **Settings → Security and tokens**, name it `hermes`, choose **Chat only**, create, copy.

**3. Start Hermes through Outpost**, on the machine that has Hermes and the `outpost` program:

```sh
export OUTPOST_CONTROLLER=https://controller.example.local:8443
export OUTPOST_CHAT_TOKEN=YOUR-TOKEN
outpost launch hermes --local --trust      # --trust only the first time, for a controller with its own certificate
```

That is all: launch gives Hermes the address, the token, the certificate and the context size. This Hermes has a home of its own in your user config folder (`outpost/hermes/`), with its own memory, skills and sessions. Your `~/.hermes` is not touched, so a plain `hermes` is as before. `--model NAME` picks a loaded model instead of `auto`, and Hermes's own arguments go after `--` (`outpost launch hermes --local -- chat -q "hello"`). It stops with the reason if the model's context is under 64,000. See [outpost launch](chat-and-api.md#start-a-coding-tool-on-the-cluster-outpost-launch) for how it works.

To keep your own model and memory and only hand work to the cluster, add the cluster's [MCP server](chat-and-api.md#connect-an-agent-hermes-aider-open-webui-and-others) to your own Hermes instead; there is no launch mode for that.

### By hand instead

For Hermes without the `outpost` program, to keep your own memory and skills, for a gateway running as a service, or to make the cluster Hermes's own default.

**Get the controller's certificate** (skip this if you installed your own trusted one). On the machine that runs Hermes:

```sh
openssl s_client -connect controller.example.local:8443 </dev/null 2>/dev/null | openssl x509 > ~/.hermes/outpost.crt
```

This takes the certificate from whatever answers at that address, so compare it once with `openssl x509 -noout -fingerprint -sha256 -in ~/.hermes/outpost.crt` against the controller's own `tls.crt` if you do not trust the network in between.

**Point Hermes at the cluster** in `~/.hermes/config.yaml`:

```yaml
model:
  provider: custom:outpost
  default: auto
providers:
  outpost:
    api: https://controller.example.local:8443/v1
    api_key: YOUR-TOKEN
    ssl_ca_cert: /home/you/.hermes/outpost.crt
    default_model: auto
```

Then run `hermes`. `auto` uses whatever is loaded; a model's name instead of `auto` picks that one.

**What to expect**

- **The first answer of a session is the slowest.** Hermes sends about 10,000 tokens of instructions and tool descriptions before your question. Later turns reuse what the model has read.
- **A small model on a CPU is slow.** On the test machine (4 CPU cores, Qwen3.5 2B) the first answer took over 3 minutes and later tool steps 30 to 60 seconds. One answer may take up to an hour. An answer also stops at 4,096 tokens, and Hermes then asks for the rest by itself; the long test answer took 34 minutes to reach that.
- **Load the model before you start Hermes.** (`outpost launch` checks this for you.) A request that names a model which is not loaded does load it, but with the library's context size. Hermes then refuses it as too small (on screen it may only say "This conversation has grown too long"; `~/.hermes/logs/agent.log` has the reason). With `auto` and nothing loaded, Hermes cannot know the size in advance, and the first request can fail.
- **"Context window … below the minimum 64,000"** or **"grown too long"** on your first message means step 1: load the model again with a larger context.
- **Unused models may be changed.** If requests or chats load other models on the same node, check the context again after it comes back.

**Tried on 2026-12-27** with Hermes Agent from its main branch (commit `95e707d`), one Linux machine, a real llama.cpp and Qwen3.5 2B: a plain question, a task of four tool steps (write a file, run a command, read it back), a long answer, and a model named while it was not loaded. Not tried: Windows, macOS, a GPU, the chat platforms Hermes connects to (Telegram and the rest), its interactive setup, or pictures. `outpost launch hermes --local` was tried the same day with Hermes 0.19.0 and its main branch (commit `95dbb62`) on the test rig's stand-in model: a first run, a one-off and a chat message. Not tried with it: a real model, Windows or macOS.

## OpenClaw

[OpenClaw](https://github.com/openclaw/openclaw) is a personal assistant that runs on your own machine: it reads and writes files, runs commands, keeps notes about you and can answer in messaging apps. It can do its thinking on your cluster's models.

**What you give it.** OpenClaw acts with every right of the account that starts it: your files, your programs, your network. Text it reads (a web page, a mail, a chat message) can try to talk it into something, and a small local model is easier to fool than a large one. Run it under an account, or better on a virtual machine, that holds nothing precious, and not on the controller. One OpenClaw is for one person: its makers do not support people who do not trust each other sharing a copy.

**1. Load a model with 64K context.** On the **Nodes** page choose **Load model…**, pick a model that is trained for tools, and set **Context size** to 65,536. From a terminal: `outpost models load MODEL --node NODE --ctx 65536`.

**2. Make a token.** **Settings → Security and tokens**, name it `openclaw`, choose **Chat only**, create, copy.

**3. Start OpenClaw through Outpost**, on the machine that has [OpenClaw](https://docs.openclaw.ai/install) and the `outpost` program:

```sh
export OUTPOST_CONTROLLER=https://controller.example.local:8443
export OUTPOST_CHAT_TOKEN=YOUR-TOKEN
outpost launch openclaw --local --trust     # --trust only the first time, for a controller with its own certificate
```

After some seconds it prints a link: open it on the same computer, and OpenClaw's web page is signed in. The link works once, for 10 minutes; the browser stays signed in after that. OpenClaw runs until you press Ctrl+C. Its own setup is not needed: launch gives it the address, the token, the certificate and the context size.

- **Its own folder.** This OpenClaw lives in `outpost/openclaw/` in your user config folder, with its own memory, sessions and workspace. Your `~/.openclaw` is not touched. What you change in its settings stays, except the cluster's address, the model that answers and where the gateway runs, which launch writes again each time.
- **It asks before it runs a command you have not allowed yet.** OpenClaw's own default is to run any command without asking. Launch starts a new folder with asking on (`tools.exec.mode` is `ask`), and the question appears as a card in the web page. A few harmless commands, and reading and writing files, do not ask.
- **A new sign-in link** (another browser, or the first one ran out): leave OpenClaw running, and in a second terminal with the same two variables run `outpost launch openclaw --local -- dashboard`.
- **In the terminal instead:** `outpost launch openclaw --local -- chat`, with OpenClaw's web page stopped, since one folder runs one OpenClaw. The terminal cannot show the question before a command, so there every command that would need it fails.
- **Other commands** of OpenClaw go after `--` in the same way.

### Give it the cluster's tools

With Outpost's [MCP server](chat-and-api.md#outpost-as-an-mcp-server-claude-code-claude-desktop) OpenClaw can also start chats on other models and whole tasks, and fetch their files. The controller picks the node. It needs an **MCP only** token; tasks and chats started with it are its owner's. For your own OpenClaw:

```sh
export CLUSTER_MCP_KEY=YOUR-MCP-TOKEN      # must also be set whenever OpenClaw starts
openclaw mcp set outpost '{"url":"https://controller.example.local:8443/mcp","transport":"streamable-http","headers":{"Authorization":"Bearer ${CLUSTER_MCP_KEY}"}}'
```

For the one that launch starts, the same with `outpost launch openclaw --local -- mcp set outpost …` in place of `openclaw mcp set outpost …`.

OpenClaw shows its model about 20 tools at first and lets it search for the other 50, Outpost's among them. A small model may not find them: with Qwen3.5 2B the hand-off worked only after `tools` in OpenClaw's settings was cut down to `{"allow": ["outpost__start_chat", "outpost__list_models", "outpost__chat_reply"], "toolSearch": false}`. Try a larger model first.

### By hand instead

For OpenClaw without the `outpost` program, or to keep your own memory and settings. Save the controller's certificate as in [the Hermes recipe](#by-hand-instead) (skip it if you installed a trusted one), start OpenClaw with `NODE_EXTRA_CA_CERTS=/path/to/outpost.crt`, and add to `~/.openclaw/openclaw.json`:

```json5
{
  models: { providers: { outpost: {
    baseUrl: "https://controller.example.local:8443/v1",
    apiKey: "YOUR-TOKEN",
    api: "openai-completions",
    timeoutSeconds: 3600,              // a slow node reads the first prompt for minutes
    models: [{ id: "auto", name: "Outpost", input: ["text"], contextWindow: 65536, maxTokens: 8192,
      reasoning: true, compat: { thinkingFormat: "qwen-chat-template" } }],
  } } },
  agents: { defaults: { model: { primary: "outpost/auto" } } },
  tools: { exec: { mode: "ask" } },    // ask before running a command
}
```

`contextWindow` must be what the model was loaded with: OpenClaw shortens its history to fit it.

**What to expect**

- **The first answer is the slowest.** OpenClaw sends about 9,000 tokens of instructions and tool descriptions before your question; later turns reuse them. On the test machine (4 CPU cores, Qwen3.5 2B) the first answer took 2 minutes and the steps after it 20 to 35 seconds.
- **A thinking model may think for minutes** before each step on a slow node. `/think off` in OpenClaw's chat turns that off for the chat.
- **It checks for its own updates** once a day, at its makers' server, while its gateway runs. `OPENCLAW_NO_AUTO_UPDATE=1` in the environment stops that.
- **Its messaging apps are its own.** Telegram, Discord and the rest are set up inside OpenClaw and talk to OpenClaw, not to Outpost's chats.

**Tried on 2026-12-27** with OpenClaw 2026.12.22 on one Linux machine, with a real llama.cpp and Qwen3.5 2B: a question, a task of three tool steps (write a file, run a command, report), `outpost launch openclaw --local` with its web page, a command approved there, and a chat handed to the cluster with Outpost's tools. Not tried: Windows, macOS, a GPU, messaging apps, pictures, or OpenClaw as a background service (it would need the token in its own environment).

## Other tools

Anything that speaks the OpenAI, Anthropic or Ollama API works the same way; see [The Anthropic and Ollama APIs](chat-and-api.md#the-anthropic-and-ollama-apis) and [Connect an agent](chat-and-api.md#connect-an-agent-hermes-aider-open-webui-and-others). Browser-based tools need their origin listed under *Connect a tool* (CORS).
