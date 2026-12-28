# Integration recipes

Short recipes for wiring Outpost into tools people already run: Open WebUI, LiteLLM, n8n, Home Assistant, Hermes Agent and OpenClaw (which Outpost can also [install](#hermes-in-outpost) [itself](#openclaw-in-outpost)), and for using MCP servers that run as a local program. They use only what Outpost already has: the OpenAI-compatible API, the Ollama API, saved-task run addresses and the notification webhook (see [Chat, the API and cloud planners](chat-and-api.md) and [Operations](operations.md#notifications)). Nothing here needs a change on the cluster.

**Before you start.**
- Make an API token under Settings → Security and tokens → API tokens. **Chat only** is right for anything that just asks a model questions; use **Run saved tasks** for a script that starts a saved task. Make one token per tool, so you can revoke one without touching the others.
- The examples use `https://192.0.2.10:8443` for the controller and `<token>` for the token. Replace them with your own.
- The controller's certificate is self-signed unless you installed your own. Tools running in Docker or on another machine must trust it, or be told to skip verification for this one host. Each recipe says where. The cleaner fix is a certificate they can check: have Outpost [make one other apps trust](operations.md#a-certificate-other-apps-trust) and add its `outpost-ca.crt` to the tool (`NODE_EXTRA_CA_CERTS`, `SSL_CERT_FILE`, a mounted CA file), or install a certificate of your own.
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

The steps are also in short under **Settings → Integrations → Home Assistant**.

Home Assistant runs wherever you already have it; Outpost does not install or host it. It can be connected both ways, and you can do either one alone:

- [Home Assistant thinks with your cluster's models](#home-assistant-uses-your-models): its voice and text assistant controls your devices, and the model runs on your nodes.
- [An Outpost chat controls your home](#an-outpost-chat-controls-your-home): "turn on the kitchen lights" in a chat.

It can also [hear from Outpost and start saved tasks](#notifications-and-saved-tasks).

**Tried on 2026-12-27** with Home Assistant 2026.12.3 in Docker with its demo devices, one Linux machine, a real llama.cpp and Qwen3.5 2B on 4 CPU cores. Both directions switched lights. **Not tried:** Home Assistant OS, real devices, voice (speech to text and back), a GPU, other models, or installing Additional CA from the Marketplace (its files were copied in by hand). The certificate step below, with Outpost's own authority, was tried the same day with the same Home Assistant: its own certificate check refused the controller before, and accepted it with Additional CA and nothing but the downloaded `outpost-ca.crt` (after the second restart). The lights were not switched again with that certificate.

### Home Assistant uses your models

This uses Home Assistant's own **llama.cpp** integration (in Home Assistant 2026.8 or newer), which works with any OpenAI-compatible server.

**1. Load a model for tools with room to read.** On the **Nodes** page choose **Load model…**, pick a model that is trained for tools and set **Context size** to 16,384 or more. Home Assistant sends its instructions and a description of every action with each request: about 5,700 tokens with six demo lights, and more with more exposed devices.

**2. Give the controller a certificate Home Assistant accepts.** Home Assistant has no "ignore the certificate" switch, so it cannot connect to the certificate Outpost makes for itself. If your controller already has a publicly trusted certificate (for example from Let's Encrypt), skip this step.

- In Outpost, open **Settings → Security and tokens → HTTPS certificate** (under Advanced). Under **A certificate other apps trust**, check that the list holds the name or address Home Assistant will use for the controller, and press **Make a certificate other apps can trust**. Outpost makes a small certificate authority of its own and issues its certificate from it. Nodes take over the new certificate by themselves, and the page loads again and your browser asks once more to accept it. Outpost renews the certificate by itself from then on ([more](operations.md#a-certificate-other-apps-trust)).
- On the same card, **Download** `outpost-ca.crt`. This is the authority's certificate; it holds nothing secret.
- In Home Assistant, install **Additional CA** ([hass-additional-ca](https://github.com/Athozs/hass-additional-ca), not part of Home Assistant; from the Marketplace in 2026.11 or newer, through HACS before that). Copy `outpost-ca.crt` to the folder `additional_ca` in your Home Assistant configuration folder, add this to `configuration.yaml` and restart:

  ```yaml
  additional_ca:
    outpost: outpost-ca.crt
  ```

  If the log then says the certificate is missing and Home Assistant needs to be restarted, restart once more.

This has to be done once. A renewed certificate, and one issued again for another name, come from the same authority, so Home Assistant keeps accepting them.

<details><summary>With an authority you make yourself instead</summary>

To keep the authority's key off the controller, make the authority by hand on a machine with OpenSSL 3, with your controller's name and address in place of the examples:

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


Paste `outpost.crt` followed by `home-ca.crt` as the certificate, and `outpost.key` as the key, under **Your own certificate** on the same card, then **Use this certificate**. Give Additional CA `home-ca.crt` instead of `outpost-ca.crt`. Keep `home-ca.key` somewhere safe: anyone who has it can make certificates that Home Assistant will believe. The certificate ends after 825 days; make and upload a new one before then with the last two commands.

</details>

Additional CA does not work with the self-signed certificate a controller starts with: that is not a certificate authority, and Home Assistant leaves it out. A Home Assistant that you run in Docker yourself can instead be given the environment variable `REQUESTS_CA_BUNDLE`, pointing at a file with the usual public certificates followed by Outpost's (this was not tried).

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

## Hermes in Outpost

[Hermes Agent](https://github.com/NousResearch/hermes-agent) (Nous Research) is an assistant that works on longer jobs by itself, remembers how you work and can run on a schedule. Outpost can install it on the controller, give every account its own, and keep it up to date. To run Hermes on your own computer instead, see [the next section](#hermes-agent).

**Set it up (admin).**
1. Open **Settings → Integrations → Hermes** and choose **Install Hermes**. Outpost downloads the makers' own release from Docker Hub (about 1.4 GB, no Docker needed), unpacks it (about 4 GB), starts it once to see that it works, and switches it on. The controller needs about 8 GB of free disk while it installs.
2. [Load a model](models.md) with a context of 64,000 or more. Hermes refuses to work with less.
3. If the controller has a firewall, open TCP port **8446** beside 8443: Hermes's page has a port of its own.

**Use it.** **Hermes** in the sidebar opens your Hermes in a new tab. It is made at that moment, so the first time takes about half a minute; an account that never opens it has no copy, no files and no token there. The card in Settings shows an admin who has a copy. If Outpost uses its own certificate, the browser shows its warning once more for this port. There is nothing to sign in to: your Outpost sign-in counts, and signing out of Outpost closes Hermes's page too.

**What it does with your cluster.** Hermes is set up to use Outpost and nothing else has to be filled in:
- It thinks with your nodes' models. It asks the controller, and the controller picks the node, among those whose loaded model has room for 64,000 tokens.
- It can hand Outpost tasks and read their results, through the [MCP server](chat-and-api.md#connect-an-agent-hermes-aider-open-webui-and-others). It acts as your account: it reaches your tasks, not other people's, also when you are an admin. A plan it asked for waits for your approval in Outpost unless **Let MCP approve plans** is on. Hermes reads web pages, and approving starts commands on your nodes, so leave that off if you want to see each plan first. The other settings under **Settings → Connections → MCP server**, such as whether an agent may use paid planners, count for Hermes too.

**What it can reach.** Hermes can run commands, so each one is sealed off on the controller. It sees its own files and the public internet. It does not see Outpost's keys and data, other accounts' Hermes, other programs, or your home network (so no NAS or printer either). It holds no Outpost password or token. The internet goes through the controller, web pages only (http and https, on ports 80, 443, 8080 and 8443); with Local-only mode on there is none. Each may use up to 3 GB of memory and keep up to 20 GB of files; one that keeps more is stopped until an admin deletes its data.

**Good to know.**
- **Its clock** is in your time zone: Outpost takes it from your browser when you open Hermes, or else uses the controller's. A Hermes that already ran when your zone changed takes the new one at its next start (**Restart** on its card in Settings).
- Once opened, a Hermes stays running (about 0.6 GB of memory each), because its schedules need it. It stops when Hermes is switched off, when the account is disabled, and when the controller has less than 2 GB of free disk. It runs on through a restart or an update of Outpost.
- **Updates** come at night, between 2 and 5 o'clock on the controller's clock, or when you choose **Update now**. The new version is tried first with empty data, then each running Hermes is restarted on it, which ends what it is doing at that moment. If most do not come up again, everybody goes back to the version before; what the new version changed in someone's data by then stays changed.
- **Backups:** Outpost's backups do not hold what Hermes remembers. It is in `hermes/home/` in the controller's data folder.
- **Delete data…** beside an account removes everything its Hermes keeps. Deleting the account does too. **Remove Hermes…** removes the program and everybody's data.

**Not available** when the controller runs in a container, on Windows or on a Mac, or was not installed as a service.

**Untested:** arm64 controllers, and controllers on another Linux than Debian 13.

## OpenClaw in Outpost

[OpenClaw](https://openclaw.ai) is a personal assistant that runs commands, works on a schedule and can answer you in messaging apps. Outpost can install it on the controller and give every account its own, in the same way as [Hermes](#hermes-in-outpost); you can have either, both or none. To run OpenClaw on your own computer instead, see [below](#openclaw).

**Set it up (admin).**
1. Open **Settings → Integrations → OpenClaw** and choose **Install OpenClaw**. Outpost downloads the makers' own release from GitHub (about 0.7 GB, no Docker needed), unpacks it (about 2 GB), starts it once to see that it works, and switches it on. The controller needs about 5 GB of free disk while it installs.
2. [Load a model](models.md) with a context of 64,000 or more. OpenClaw's own instructions take about 10,000 tokens of every question, and small models get lost in its many tools: take the largest you have.
3. If the controller has a firewall, open TCP port **8447** beside 8443: OpenClaw's page has a port of its own.

**Use it.** **OpenClaw** in the sidebar opens your OpenClaw in a new tab, signed in as you. It is made at that moment, so the first time takes up to a minute.

**What it does with your cluster.** The model provider **outpost** and the MCP server **outpost** are filled in, as with Hermes: the controller picks a node with room for 64,000 tokens, and what OpenClaw starts is yours. It reaches your own tasks only, and a plan it asked for waits for your approval in Outpost unless **Let MCP approve plans** is on. Outpost writes those two, the way in to its page and the way out to the internet again at every start; everything else in OpenClaw's settings is yours to change and stays. Models of other makers can be added in OpenClaw with your own keys, but after a restart it starts with your cluster's again.

**What it can reach.** The same as [Hermes](#hermes-in-outpost): its own files and the public internet by web addresses, not Outpost's keys and data, other accounts, or your home network. In there it runs commands without asking, which is OpenClaw's own default. You can have it ask first, per chat, beside the message box in OpenClaw (**Ask me**).

**Messaging apps.** You connect OpenClaw to Telegram, Discord and others inside OpenClaw, each person for themselves. That is another thing than [Outpost's own Telegram and Discord](operations.md#telegram), which bring Outpost's alerts, chats and tasks to your phone. Use a bot of its own for each: two programs cannot share one Telegram bot. Apps that need more than web addresses (IRC, email over IMAP), or a web address of yours that they can call, do not work from in there.

**Good to know.**
- **Its clock** is in your time zone: Outpost takes it from your browser when you open OpenClaw, or else uses the controller's. An OpenClaw that already ran when your zone changed takes the new one at its next start (**Restart** on its card in Settings).
- Its **memory search** goes by words, not by meaning: OpenClaw says "vector recall degraded" in its log. It is not connected to Outpost's embedding models, because it would stop searching altogether whenever there is none.
- **Lines in its log that mean nothing here:** no exec isolation (`Delegate=yes`), no systemd stop timeout, a failed page-cache warm, and config notifications, for which it looks at the file from time to time instead. They come from the seal, which stays as it is.
- Once opened, an OpenClaw stays running (about 1.2 GB of memory each), because its schedules and messaging apps need it.
- Its **own updater** is switched off: Outpost updates it at night, tries the new version first and goes back when it does not start, as with Hermes. OpenClaw's makers release often; the switch **Update OpenClaw at night** stops that.
- It has no web browser of its own in there, so its browser tool is switched off. Reading web pages works.
- **Backups**, **Delete data…** and **Remove OpenClaw…** work as with Hermes. Its data is in `openclaw/home/` in the controller's data folder.

**Not available** when the controller runs in a container, on Windows or on a Mac, or was not installed as a service.

**Untested:** arm64 controllers, its messaging apps, and controllers on another Linux than Debian 13.

## Hermes Agent

This is about Hermes on your own computer. For one that Outpost installs and runs, see [above](#hermes-in-outpost).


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

This is OpenClaw on your own computer. Outpost can also run it for you: [OpenClaw in Outpost](#openclaw-in-outpost).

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
