// The official JavaScript client libraries (openai, @anthropic-ai/sdk, ollama) against the rig, as an app would use
// them. Started by ../clientlibs.py. Arguments: the controller's address, a Chat only token.
// Every request starts with "client test": fake_llama_server.py gives those quick, fixed answers (client_turn).
import assert from "node:assert/strict";
import OpenAI from "openai";
import { zodResponseFormat, zodTextFormat } from "openai/helpers/zod";
import Anthropic from "@anthropic-ai/sdk";
import { zodOutputFormat } from "@anthropic-ai/sdk/helpers/zod";
import { betaZodTool } from "@anthropic-ai/sdk/helpers/beta/zod";
import { Ollama } from "ollama";
import { z } from "zod";
import * as undici from "undici";

const [URL_, TOKEN, ONLY = ""] = process.argv.slice(2);
const MODEL = "tiny-test", EMBED = "nomic-embed-text-v1.5-q8", HELLO = "Hello from the test model.";
const PNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==";
const SCHEMA = { type: "object", properties: { city: { type: "string" } }, required: ["city"] };
const Person = z.object({ name: z.string(), age: z.number() });
const ADA = { name: "Ada", age: 36 };
const oa = new OpenAI({ baseURL: URL_ + "/v1", apiKey: TOKEN, maxRetries: 0 });
const an = new Anthropic({ baseURL: URL_ + "/anthropic", apiKey: TOKEN, maxRetries: 0 });
const ol = new Ollama({ host: URL_ + "/ollama", headers: { Authorization: "Bearer " + TOKEN } });
const user = (t) => [{ role: "user", content: "client test: " + t }];
const all = async (s) => { const out = []; for await (const x of s) out.push(x); return out; };
const cities = (l) => assert.deepEqual(l, ["Paris", "Rome"]);
const checks = {};
const kind = process.versions.bun ? "bun" : "js";

/** The node must be free again at once: an answer nobody waits for must not keep it busy. */
async function free(when) {
  const t = Date.now();
  await oa.chat.completions.create({ model: MODEL, messages: user("hi") });
  assert.ok(Date.now() - t < 4000, "the node was still busy " + when);
}

// ---- openai
const OATOOL = [{ type: "function", function: { name: "get_weather", description: "Weather", parameters: SCHEMA } }];
checks.openai_plain_and_stream = async () => {
  const r = await oa.chat.completions.create({ model: MODEL, messages: user("hi") });
  assert.equal(r.choices[0].message.content, HELLO);
  assert.equal(r.usage.total_tokens, 30);
  let c = await all(await oa.chat.completions.create({ model: MODEL, messages: user("hi"), stream: true }));
  assert.equal(c.map((x) => x.choices[0].delta.content ?? "").join(""), HELLO);
  c = await all(await oa.chat.completions.create({ model: MODEL, messages: user("hi"), stream: true, stream_options: { include_usage: true } }));
  assert.equal(c.at(-1).usage?.total_tokens, 30);
  assert.equal(c.at(-1).choices.length, 0);
  assert.ok(c.slice(0, -1).every((x) => !x.usage));
};
checks.openai_stream_helper = async () => {
  const s = oa.chat.completions.stream({ model: MODEL, messages: user("hi"), stream_options: { include_usage: true } });
  assert.equal(await s.finalContent(), HELLO);
  assert.equal((await s.totalUsage()).total_tokens, 30);
};
checks.openai_tools = async () => {
  const messages = user("use the tool twice");
  const m = (await oa.chat.completions.create({ model: MODEL, messages, tools: OATOOL })).choices[0].message;
  cities(m.tool_calls.map((t) => JSON.parse(t.function.arguments).city));
  messages.push(m, ...m.tool_calls.map((t) => ({ role: "tool", tool_call_id: t.id, content: JSON.parse(t.function.arguments).city + " is sunny" })));
  const r = await oa.chat.completions.create({ model: MODEL, messages, tools: OATOOL });
  assert.equal(r.choices[0].message.content, "The tools said: Paris is sunny, Rome is sunny");
  const runner = oa.chat.completions.runTools({ model: MODEL, stream: true, messages: user("use the tool twice"), tools: [{ type: "function", function: {
    name: "get_weather", description: "Weather", parameters: SCHEMA, parse: JSON.parse, function: ({ city }) => city + " is sunny" } }] });
  assert.equal(await runner.finalContent(), "The tools said: Paris is sunny, Rome is sunny");
};
checks.openai_picture_and_parse = async () => {
  const r = await oa.chat.completions.create({ model: MODEL, messages: [{ role: "user", content: [
    { type: "text", text: "client test: look" }, { type: "image_url", image_url: { url: "data:image/png;base64," + PNG } }] }] });
  assert.equal(r.choices[0].message.content, "I see 1 picture(s).");
  const p = await oa.chat.completions.parse({ model: MODEL, messages: user("who?"), response_format: zodResponseFormat(Person, "person") });
  assert.deepEqual(p.choices[0].message.parsed, ADA);
};
checks.openai_embeddings_and_models = async () => {
  const r = await oa.embeddings.create({ model: EMBED, input: ["a cat", "a dog"] });
  assert.equal(r.data.length, 2);
  assert.equal(r.data[1].embedding.length, 64);
  assert.ok(r.data[0].embedding.some((x) => x > 0));
  const ids = (await all(oa.models.list())).map((m) => m.id);
  assert.ok(ids.includes(MODEL) && ids.includes(EMBED), ids);
  assert.equal((await oa.models.retrieve(EMBED)).id, EMBED);
};
checks.openai_errors = async () => {
  await assert.rejects(oa.chat.completions.create({ model: "nope", messages: user("hi") }), (e) => e instanceof OpenAI.NotFoundError && e.code === "model_not_found");
  await assert.rejects(new OpenAI({ baseURL: URL_ + "/v1", apiKey: "wrong", maxRetries: 0 }).models.list(), OpenAI.AuthenticationError);
  await assert.rejects(oa.chat.completions.create({ model: MODEL, messages: user("refuse") }), (e) => e instanceof OpenAI.BadRequestError && e.code === "context_length_exceeded");
  await assert.rejects(async () => all(await oa.chat.completions.create({ model: MODEL, messages: user("refuse"), stream: true })), OpenAI.APIError);
};
checks.openai_timeout_and_cancel = async () => {
  await assert.rejects(oa.chat.completions.create({ model: MODEL, messages: user("quiet for 9 s") }, { timeout: 2000 }), OpenAI.APIConnectionTimeoutError);
  await free("after a time-out");
  const s = await oa.chat.completions.create({ model: MODEL, messages: user("count slowly"), stream: true });
  let n = 0;
  for await (const _ of s) if (++n === 5) break;
  await free("after a closed stream");
  const ac = new AbortController();
  setTimeout(() => ac.abort(), 500);
  await assert.rejects(oa.chat.completions.create({ model: MODEL, messages: user("quiet for 9 s") }, { signal: ac.signal }), OpenAI.APIUserAbortError);
  await free("after an abort");
};
checks.openai_responses = async () => {
  const r = await oa.responses.create({ model: MODEL, input: "client test: hi" });
  assert.equal(r.output_text, HELLO);
  assert.equal((await oa.responses.create({ model: MODEL, input: "client test: again", previous_response_id: r.id })).output_text, HELLO);
  const s = oa.responses.stream({ model: MODEL, input: "client test: think first" });
  assert.equal((await s.finalResponse()).output_text, HELLO);
  const tools = [{ type: "function", name: "get_weather", parameters: SCHEMA, strict: false }];
  const input = [{ role: "user", content: "client test: use the tool" }];
  const t = await oa.responses.create({ model: MODEL, input, tools });
  const call = t.output.find((o) => o.type === "function_call");
  input.push(...t.output, { type: "function_call_output", call_id: call.call_id, output: "sunny" });
  assert.equal((await oa.responses.create({ model: MODEL, input, tools })).output_text, "The tools said: sunny");
  const p = await oa.responses.parse({ model: MODEL, input: "client test: who?", text: { format: zodTextFormat(Person, "person") } });
  assert.deepEqual(p.output_parsed, ADA);
};

/** Node's fetch gives up after 5 minutes without headers or without the next piece. Here after 5 s, with answers that take 8 s to start. */
checks.patient_while_nothing_comes = async () => {
  if (kind === "bun") return; // has no such limit to set
  const dispatcher = new undici.Agent({ headersTimeout: 5000, bodyTimeout: 5000 });
  const fetch = (u, o) => undici.fetch(u, { ...o, dispatcher });
  const messages = user("quiet for 8 s");
  const o5 = new OpenAI({ baseURL: URL_ + "/v1", apiKey: TOKEN, maxRetries: 0, fetch });
  assert.equal((await o5.chat.completions.create({ model: MODEL, messages })).choices[0].message.content, HELLO);
  assert.equal(await o5.chat.completions.stream({ model: MODEL, messages }).finalContent(), HELLO);
  const a5 = new Anthropic({ baseURL: URL_ + "/anthropic", apiKey: TOKEN, maxRetries: 0, fetch });
  assert.equal((await a5.messages.stream({ ...base, messages }).finalMessage()).content[0].text, HELLO);
  const l5 = new Ollama({ host: URL_ + "/ollama", headers: { Authorization: "Bearer " + TOKEN }, fetch });
  assert.equal((await l5.chat({ model: MODEL, messages })).message.content, HELLO);
  assert.equal((await all(await l5.chat({ model: MODEL, messages, stream: true }))).map((x) => x.message.content).join(""), HELLO);
};

// ---- anthropic
const base = { model: MODEL, max_tokens: 100 };
const ANTOOL = [{ name: "get_weather", description: "Weather", input_schema: SCHEMA }];
checks.anthropic_plain_and_stream = async () => {
  const r = await an.messages.create({ ...base, messages: user("hi"), system: "Be brief." });
  assert.equal(r.content[0].text, HELLO);
  const m = await an.messages.stream({ ...base, messages: user("hi") }).finalMessage();
  assert.equal(m.content[0].text, HELLO);
  assert.deepEqual([m.usage.input_tokens, m.usage.output_tokens, m.stop_reason], [21, 9, "end_turn"]);
  const ev = await all(await an.messages.create({ ...base, messages: user("hi"), stream: true }));
  assert.equal(ev.at(-1).type, "message_stop");
};
checks.anthropic_tools = async () => {
  const messages = user("use the tool twice");
  const r = await an.messages.create({ ...base, messages, tools: ANTOOL });
  assert.equal(r.stop_reason, "tool_use");
  const calls = r.content.filter((b) => b.type === "tool_use");
  cities(calls.map((b) => b.input.city));
  messages.push({ role: "assistant", content: r.content }, { role: "user", content: calls.map((b) => ({ type: "tool_result", tool_use_id: b.id, content: b.input.city + " is sunny" })) });
  assert.equal((await an.messages.create({ ...base, messages, tools: ANTOOL })).content[0].text, "The tools said: Paris is sunny, Rome is sunny");
  const m = await an.messages.stream({ ...base, messages: user("use the tool twice"), tools: ANTOOL }).finalMessage();
  cities(m.content.map((b) => b.input.city));
};
checks.anthropic_tool_runner = async () => {
  const tool = betaZodTool({ name: "get_weather", description: "Weather", inputSchema: z.object({ city: z.string() }), run: ({ city }) => city + " is sunny" });
  const m = await an.beta.messages.toolRunner({ ...base, messages: user("use the tool twice"), tools: [tool] });
  assert.equal(m.content[0].text, "The tools said: Paris is sunny, Rome is sunny");
};
checks.anthropic_picture_and_parse = async () => {
  const r = await an.messages.create({ ...base, messages: [{ role: "user", content: [
    { type: "image", source: { type: "base64", media_type: "image/png", data: PNG } }, { type: "text", text: "client test: look" }] }] });
  assert.equal(r.content[0].text, "I see 1 picture(s).");
  const p = await an.messages.parse({ ...base, messages: user("who?"), output_config: { format: zodOutputFormat(Person) } });
  assert.deepEqual(p.parsed_output, ADA);
};
checks.anthropic_models = async () => {
  const ms = await all(an.models.list());
  assert.ok(ms.some((m) => m.id === MODEL) && ms.every((m) => m.display_name));
  assert.equal((await an.models.retrieve(MODEL)).id, MODEL);
  assert.ok((await an.messages.countTokens({ model: MODEL, messages: user("hi") })).input_tokens > 0);
};
checks.anthropic_errors = async () => {
  await assert.rejects(an.messages.create({ ...base, model: "nope", messages: user("hi") }), (e) => e instanceof Anthropic.NotFoundError && e.type === "not_found_error");
  await assert.rejects(new Anthropic({ baseURL: URL_ + "/anthropic", apiKey: "wrong", maxRetries: 0 }).messages.create({ ...base, messages: user("hi") }), (e) => e instanceof Anthropic.AuthenticationError && e.type === "authentication_error");
  await assert.rejects(an.messages.create({ ...base, messages: user("refuse") }), Anthropic.BadRequestError);
  await assert.rejects(an.messages.stream({ ...base, messages: user("refuse") }).finalMessage(), Anthropic.APIError);
};
checks.anthropic_timeout_and_cancel = async () => {
  await assert.rejects(an.messages.create({ ...base, messages: user("quiet for 9 s") }, { timeout: 2000 }), Anthropic.APIConnectionTimeoutError);
  await free("after a time-out");
  const s = an.messages.stream({ ...base, messages: user("count slowly") });
  s.on("text", () => s.abort());
  await assert.rejects(s.finalMessage(), Anthropic.APIUserAbortError);
  await free("after an abort");
};

// ---- ollama
checks.ollama_plain_and_stream = async () => {
  const r = await ol.chat({ model: MODEL, messages: user("hi") });
  assert.equal(r.message.content, HELLO);
  assert.ok(r.eval_count / r.eval_duration > 0, "tokens per second"); // how apps show the speed
  const p = await all(await ol.chat({ model: MODEL, messages: user("hi"), stream: true }));
  assert.equal(p.map((x) => x.message.content).join(""), HELLO);
  assert.equal((await ol.generate({ model: MODEL, prompt: "client test: hi" })).response, HELLO);
};
checks.ollama_thinking = async () => {
  const r = await ol.chat({ model: MODEL, messages: user("think first"), think: true });
  assert.deepEqual([r.message.thinking, r.message.content], ["Let me think about it.", HELLO]);
  assert.ok(!(await ol.chat({ model: MODEL, messages: user("think first"), think: false })).message.thinking);
};
checks.ollama_tools_picture_format = async () => {
  const messages = user("use the tool twice");
  const r = await ol.chat({ model: MODEL, messages, tools: OATOOL });
  cities(r.message.tool_calls.map((c) => c.function.arguments.city));
  messages.push(r.message, ...r.message.tool_calls.map((c) => ({ role: "tool", tool_name: c.function.name, content: c.function.arguments.city + " is sunny" })));
  assert.equal((await ol.chat({ model: MODEL, messages, tools: OATOOL })).message.content, "The tools said: Paris is sunny, Rome is sunny");
  assert.equal((await ol.chat({ model: MODEL, messages: [{ role: "user", content: "client test: look", images: [PNG] }] })).message.content, "I see 1 picture(s).");
  assert.deepEqual(JSON.parse((await ol.chat({ model: MODEL, messages: user("who?"), format: z.toJSONSchema(Person) })).message.content), ADA);
};
checks.ollama_embed_and_models = async () => {
  assert.equal((await ol.embed({ model: EMBED, input: ["a cat", "a dog"] })).embeddings[1].length, 64);
  assert.equal((await ol.embeddings({ model: EMBED, prompt: "a cat" })).embedding.length, 64);
  assert.ok((await ol.list()).models.some((m) => m.name === MODEL));
  assert.ok((await ol.ps()).models.some((m) => m.name === MODEL && new Date(m.expires_at) > new Date()));
  assert.ok((await ol.show({ model: MODEL })).capabilities.includes("completion"));
  assert.ok((await ol.version()).version);
};
checks.ollama_errors_and_cancel = async () => {
  await assert.rejects(ol.chat({ model: "nope", messages: user("hi") }), (e) => e.status_code === 404 && e.message.includes("nope"));
  await assert.rejects(new Ollama({ host: URL_ + "/ollama" }).list(), (e) => e.status_code === 401 && e.message.includes("token"));
  await assert.rejects(async () => all(await ol.chat({ model: MODEL, messages: user("refuse"), stream: true })), /context/);
  const s = await ol.chat({ model: MODEL, messages: user("count slowly"), stream: true });
  setTimeout(() => s.abort(), 300);
  await assert.rejects(all(s), { name: "AbortError" });
  await free("after an abort");
};

let failed = 0;
const names = Object.keys(checks).filter((n) => n.includes(ONLY));
for (const n of names) {
  const t = Date.now();
  try { await checks[n](); console.log(`ok    ${kind} ${n} (${((Date.now() - t) / 1000).toFixed(1)} s)`); }
  catch (e) { failed++; console.log(`FAIL  ${kind} ${n}: ${e.name}: ${String(e.message).slice(0, 400)}${ONLY ? "\n" + e.stack : ""}`); }
}
console.log(`${kind}: ${names.length} checks, ${failed} failed`);
process.exit(failed ? 1 : 0);
