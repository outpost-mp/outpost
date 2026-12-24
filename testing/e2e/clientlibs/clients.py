# The official Python client libraries (openai, anthropic, ollama) against the rig, as an app would use them.
# Started by ../clientlibs.py. Arguments: the controller's address, a Chat only token.
# Every request starts with "client test": fake_llama_server.py gives those quick, fixed answers (client_turn).
import asyncio, base64, json, sys, time, traceback
import anthropic, ollama, openai
from pydantic import BaseModel

URL, TOKEN = sys.argv[1], sys.argv[2]
ONLY = sys.argv[3] if len(sys.argv) > 3 else ""
MODEL, EMBED = "tiny-test", "nomic-embed-text-v1.5-q8"
PNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
HELLO = "Hello from the test model."
SCHEMA = {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}

class Person(BaseModel):
    name: str
    age: int

oa = openai.OpenAI(base_url=URL + "/v1", api_key=TOKEN, max_retries=0)
an = anthropic.Anthropic(base_url=URL + "/anthropic", api_key=TOKEN, max_retries=0)
ol = ollama.Client(host=URL + "/ollama", headers={"Authorization": "Bearer " + TOKEN})
CHECKS = []
def check(f): CHECKS.append(f); return f
def user(text): return [{"role": "user", "content": "client test: " + text}]
def raises(kind, f):
    try: f()
    except kind as e: return e
    raise AssertionError(f"no {kind.__name__}")

# ---- openai
OATOOL = [{"type": "function", "function": {"name": "get_weather", "description": "Weather", "parameters": SCHEMA}}]

@check
def openai_plain():
    r = oa.chat.completions.create(model=MODEL, messages=user("hi"))
    assert r.choices[0].message.content == HELLO and r.choices[0].finish_reason == "stop" and r.usage.total_tokens == 30, r

@check
def openai_stream():
    chunks = list(oa.chat.completions.create(model=MODEL, messages=user("hi"), stream=True))
    assert "".join(c.choices[0].delta.content or "" for c in chunks) == HELLO, chunks  # choices[0] on every chunk, as most apps read it
    assert all(c.usage is None for c in chunks), "usage nobody asked for"

@check
def openai_stream_usage():
    chunks = list(oa.chat.completions.create(model=MODEL, messages=user("hi"), stream=True, stream_options={"include_usage": True}))
    assert chunks[-1].choices == [] and chunks[-1].usage and chunks[-1].usage.total_tokens == 30, chunks[-1]
    assert all(c.usage is None for c in chunks[:-1])

@check
def openai_tools():
    msgs = user("use the tool twice")
    r = oa.chat.completions.create(model=MODEL, messages=msgs, tools=OATOOL)
    m = r.choices[0].message
    assert r.choices[0].finish_reason == "tool_calls" and [json.loads(t.function.arguments)["city"] for t in m.tool_calls] == ["Paris", "Rome"], r
    assert m.content is None, repr(m.content)
    msgs = msgs + [m] + [{"role": "tool", "tool_call_id": t.id, "content": json.loads(t.function.arguments)["city"] + " is sunny"} for t in m.tool_calls]
    r = oa.chat.completions.create(model=MODEL, messages=msgs, tools=OATOOL)
    assert r.choices[0].message.content == "The tools said: Paris is sunny, Rome is sunny", r

@check
def openai_tools_stream_helper():
    with oa.chat.completions.stream(model=MODEL, messages=user("use the tool twice"), tools=OATOOL) as s:
        for _ in s: pass
        m = s.get_final_completion().choices[0].message
    assert [json.loads(t.function.arguments)["city"] for t in m.tool_calls] == ["Paris", "Rome"] and len({t.id for t in m.tool_calls}) == 2, m

@check
def openai_picture():
    r = oa.chat.completions.create(model=MODEL, messages=[{"role": "user", "content": [
        {"type": "text", "text": "client test: look"}, {"type": "image_url", "image_url": {"url": "data:image/png;base64," + PNG, "detail": "low"}}]}])
    assert r.choices[0].message.content == "I see 1 picture(s).", r

@check
def openai_parse():
    r = oa.chat.completions.parse(model=MODEL, messages=user("who?"), response_format=Person)
    assert r.choices[0].message.parsed == Person(name="Ada", age=36), r

@check
def openai_length():
    r = oa.chat.completions.create(model=MODEL, messages=user("too long"), max_completion_tokens=5)
    assert r.choices[0].finish_reason == "length", r

@check
def openai_embeddings():
    r = oa.embeddings.create(model=EMBED, input=["a cat", "a dog"])
    assert len(r.data) == 2 and len(r.data[0].embedding) == 64 and isinstance(r.data[0].embedding[0], float) and r.usage.prompt_tokens, r
    assert len(oa.embeddings.create(model=EMBED, input="a cat", encoding_format="float").data[0].embedding) == 64
    assert len(oa.embeddings.create(model=EMBED, input="a cat", dimensions=16).data[0].embedding) == 16

@check
def openai_models():
    ids = [m.id for m in oa.models.list()]
    assert MODEL in ids and EMBED in ids, ids
    assert oa.models.retrieve(MODEL).id == MODEL and oa.models.retrieve(EMBED).id == EMBED

@check
def openai_errors():
    e = raises(openai.NotFoundError, lambda: oa.chat.completions.create(model="nope", messages=user("hi")))
    assert "nope" in e.message and e.type, e.body
    assert e.code == "model_not_found", e.code
    raises(openai.AuthenticationError, lambda: openai.OpenAI(base_url=URL + "/v1", api_key="wrong", max_retries=0).models.list())
    raises(openai.BadRequestError, lambda: oa.chat.completions.create(model=MODEL, messages=[]))
    e = raises(openai.BadRequestError, lambda: oa.chat.completions.create(model=MODEL, messages=user("refuse")))  # not a 5xx: trying again cannot help
    assert e.code == "context_length_exceeded", e.body
    raises(openai.APIError, lambda: list(oa.chat.completions.create(model=MODEL, messages=user("refuse"), stream=True)))

@check
def openai_timeout():
    t = time.time()
    raises(openai.APITimeoutError, lambda: oa.with_options(timeout=2).chat.completions.create(model=MODEL, messages=user("quiet for 9 s")))
    assert time.time() - t < 6, time.time() - t
    assert_free("after a time-out")

@check
def openai_cancel():
    s = oa.chat.completions.create(model=MODEL, messages=user("count slowly"), stream=True)
    for i, _ in enumerate(s):
        if i == 5: break
    s.close()
    assert_free("after a closed stream")

@check
def openai_async():
    async def go():
        async with openai.AsyncOpenAI(base_url=URL + "/v1", api_key=TOKEN, max_retries=0) as c:
            return "".join([x.choices[0].delta.content or "" async for x in await c.chat.completions.create(model=MODEL, messages=user("hi"), stream=True)])
    assert asyncio.run(go()) == HELLO

@check
def openai_responses():
    r = oa.responses.create(model=MODEL, input="client test: hi")
    assert r.output_text == HELLO and r.status == "completed" and r.usage.total_tokens == 30, r
    r2 = oa.responses.create(model=MODEL, input="client test: again", previous_response_id=r.id)
    assert r2.output_text == HELLO

@check
def openai_responses_stream():
    with oa.responses.stream(model=MODEL, input="client test: think first") as s:
        kinds = [e.type for e in s]
        r = s.get_final_response()
    assert r.output_text == HELLO and "response.output_text.delta" in kinds, kinds

@check
def openai_responses_tools():
    tools = [{"type": "function", "name": "get_weather", "parameters": SCHEMA, "strict": False}]
    items = [{"role": "user", "content": "client test: use the tool"}]
    r = oa.responses.create(model=MODEL, input=items, tools=tools)
    call = next(o for o in r.output if o.type == "function_call")
    assert json.loads(call.arguments) == {"city": "Paris"}
    items += r.output + [{"type": "function_call_output", "call_id": call.call_id, "output": "sunny"}]
    assert oa.responses.create(model=MODEL, input=items, tools=tools).output_text == "The tools said: sunny"
    with oa.responses.stream(model=MODEL, input="client test: use the tool", tools=tools) as s:
        assert next(o for o in s.get_final_response().output if o.type == "function_call").name == "get_weather"

@check
def openai_responses_parse():
    r = oa.responses.parse(model=MODEL, input="client test: who?", text_format=Person)
    assert r.output_parsed == Person(name="Ada", age=36), r
    r = oa.responses.create(model=MODEL, input=[{"role": "user", "content": [{"type": "input_text", "text": "client test: look"}, {"type": "input_image", "image_url": "data:image/png;base64," + PNG, "detail": "auto"}]}])
    assert r.output_text == "I see 1 picture(s).", r

@check
def patient_while_nothing_comes():
    """A client that gives up after 5 s without a byte (the libraries: 5 to 10 minutes) waits out an answer that takes 8 s to start."""
    long = user("quiet for 8 s")
    o5, a5 = oa.with_options(timeout=5), an.with_options(timeout=5)
    l5 = ollama.Client(host=URL + "/ollama", headers={"Authorization": "Bearer " + TOKEN}, timeout=5)
    assert o5.chat.completions.create(model=MODEL, messages=long).choices[0].message.content == HELLO
    assert "".join(c.choices[0].delta.content or "" for c in o5.chat.completions.create(model=MODEL, messages=long, stream=True)) == HELLO
    with o5.responses.stream(model=MODEL, input=long[0]["content"]) as s: assert s.get_final_response().output_text == HELLO
    with a5.messages.stream(model=MODEL, max_tokens=100, messages=long) as s: assert s.get_final_message().content[0].text == HELLO
    assert "".join(p.message.content for p in l5.chat(model=MODEL, messages=long, stream=True)) == HELLO

# ---- anthropic
ANTOOL = [{"name": "get_weather", "description": "Weather", "input_schema": SCHEMA}]

@check
def anthropic_plain():
    r = an.messages.create(model=MODEL, max_tokens=100, messages=user("hi"), system="Be brief.")
    assert r.content[0].text == HELLO and r.stop_reason == "end_turn" and r.usage.input_tokens == 21 and r.usage.output_tokens == 9, r

@check
def anthropic_stream():
    with an.messages.stream(model=MODEL, max_tokens=100, messages=user("hi")) as s:
        assert "".join(s.text_stream) == HELLO
        m = s.get_final_message()
    assert m.stop_reason == "end_turn" and m.usage.output_tokens == 9 and m.usage.input_tokens == 21, m
    assert "message_stop" in [e.type for e in an.messages.create(model=MODEL, max_tokens=100, messages=user("hi"), stream=True)]

@check
def anthropic_tools():
    msgs = user("use the tool twice")
    r = an.messages.create(model=MODEL, max_tokens=100, messages=msgs, tools=ANTOOL)
    calls = [b for b in r.content if b.type == "tool_use"]
    assert r.stop_reason == "tool_use" and [b.input["city"] for b in calls] == ["Paris", "Rome"], r
    msgs = msgs + [{"role": "assistant", "content": r.content}, {"role": "user", "content": [{"type": "tool_result", "tool_use_id": b.id, "content": b.input["city"] + " is sunny"} for b in calls]}]
    assert an.messages.create(model=MODEL, max_tokens=100, messages=msgs, tools=ANTOOL).content[0].text == "The tools said: Paris is sunny, Rome is sunny"
    with an.messages.stream(model=MODEL, max_tokens=100, messages=user("use the tool twice"), tools=ANTOOL) as s:
        m = s.get_final_message()
    assert [b.input for b in m.content] == [{"city": "Paris"}, {"city": "Rome"}] and m.stop_reason == "tool_use", m

@check
def anthropic_tool_runner():
    @anthropic.beta_tool
    def get_weather(city: str) -> str:
        """Weather in a city."""
        return city + " is sunny"
    m = an.beta.messages.tool_runner(model=MODEL, max_tokens=100, messages=user("use the tool twice"), tools=[get_weather]).until_done()
    assert m.content[0].text == "The tools said: Paris is sunny, Rome is sunny", m

@check
def anthropic_picture():
    r = an.messages.create(model=MODEL, max_tokens=100, messages=[{"role": "user", "content": [
        {"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": PNG}}, {"type": "text", "text": "client test: look"}]}])
    assert r.content[0].text == "I see 1 picture(s).", r

@check
def anthropic_parse():
    r = an.messages.parse(model=MODEL, max_tokens=100, messages=user("who?"), output_format=Person)
    assert r.parsed_output == Person(name="Ada", age=36), r

@check
def anthropic_system_turn():
    r = an.messages.create(model=MODEL, max_tokens=100, messages=user("hi") + [{"role": "system", "content": "Answer in French."}])
    assert r.content[0].text == HELLO, r

@check
def anthropic_models_and_count():
    ms = list(an.models.list())
    assert MODEL in [m.id for m in ms] and all(m.display_name and m.created_at for m in ms), ms
    assert an.models.retrieve(MODEL).id == MODEL
    root = anthropic.Anthropic(base_url=URL, api_key=TOKEN, max_retries=0)  # without /anthropic, where only messages used to work
    assert MODEL in [m.id for m in root.models.list()] and root.models.retrieve(MODEL).display_name
    assert an.messages.count_tokens(model=MODEL, messages=user("hi")).input_tokens > 0

@check
def anthropic_errors():
    e = raises(anthropic.NotFoundError, lambda: an.messages.create(model="nope", max_tokens=10, messages=user("hi")))
    assert e.type == "not_found_error", e.body
    e = raises(anthropic.AuthenticationError, lambda: anthropic.Anthropic(base_url=URL + "/anthropic", api_key="wrong", max_retries=0).messages.create(model=MODEL, max_tokens=10, messages=user("hi")))
    assert e.type == "authentication_error", e.body
    e = raises(anthropic.BadRequestError, lambda: an.messages.create(model=MODEL, max_tokens=10, messages=user("refuse")))
    assert e.type == "invalid_request_error", e.body
    e = raises(anthropic.APIStatusError, lambda: list(an.messages.create(model=MODEL, max_tokens=10, messages=user("refuse"), stream=True)))
    assert e.type == "invalid_request_error", e.body

@check
def anthropic_timeout_and_cancel():
    raises(anthropic.APITimeoutError, lambda: an.with_options(timeout=2).messages.create(model=MODEL, max_tokens=10, messages=user("quiet for 9 s")))
    with an.messages.stream(model=MODEL, max_tokens=1000, messages=user("count slowly")) as s:
        for i, _ in enumerate(s):
            if i == 5: break
    assert_free("after a closed stream")

# ---- ollama
@check
def ollama_plain():
    r = ol.chat(model=MODEL, messages=user("hi"))
    assert r.message.content == HELLO and r.done and r.done_reason == "stop", r
    assert r.eval_count / r.eval_duration * 1e9 > 0 and r.prompt_eval_duration and r.load_duration is not None, r  # apps show tokens per second this way
    assert ol.generate(model=MODEL, prompt="client test: hi").response == HELLO

@check
def ollama_stream():
    parts = list(ol.chat(model=MODEL, messages=user("hi"), stream=True))
    assert "".join(p.message.content for p in parts) == HELLO and parts[-1].done, parts
    assert "".join(p.response for p in ol.generate(model=MODEL, prompt="client test: hi", stream=True)) == HELLO

@check
def ollama_thinking():
    r = ol.chat(model=MODEL, messages=user("think first"), think=True)
    assert r.message.thinking == "Let me think about it." and r.message.content == HELLO, r
    parts = list(ol.chat(model=MODEL, messages=user("think first"), think=True, stream=True))
    assert "".join(p.message.thinking or "" for p in parts) == "Let me think about it.", parts
    assert not ol.chat(model=MODEL, messages=user("think first"), think=False).message.thinking
    assert ol.generate(model=MODEL, prompt="client test: think first", think=True).thinking == "Let me think about it."

@check
def ollama_tools():
    def get_weather(city: str) -> str:
        """Weather in a city."""
        return city + " is sunny"
    msgs = user("use the tool twice")
    r = ol.chat(model=MODEL, messages=msgs, tools=[get_weather])
    assert [c.function.arguments["city"] for c in r.message.tool_calls] == ["Paris", "Rome"], r
    msgs = msgs + [r.message] + [{"role": "tool", "tool_name": c.function.name, "content": get_weather(**c.function.arguments)} for c in r.message.tool_calls]
    assert ol.chat(model=MODEL, messages=msgs, tools=[get_weather]).message.content == "The tools said: Paris is sunny, Rome is sunny"
    assert sum(len(p.message.tool_calls or []) for p in ol.chat(model=MODEL, messages=user("use the tool twice"), tools=[get_weather], stream=True)) == 2

@check
def ollama_picture_and_format():
    r = ol.chat(model=MODEL, messages=[{"role": "user", "content": "client test: look", "images": [base64.b64decode(PNG)]}])
    assert r.message.content == "I see 1 picture(s).", r
    r = ol.chat(model=MODEL, messages=user("who?"), format=Person.model_json_schema())
    assert Person.model_validate_json(r.message.content).age == 36

@check
def ollama_embed():
    r = ol.embed(model=EMBED, input=["a cat", "a dog"])
    assert len(r.embeddings) == 2 and len(r.embeddings[0]) == 64, r
    assert len(ol.embed(model=EMBED, input="a cat").embeddings) == 1
    assert len(ol.embeddings(model=EMBED, prompt="a cat").embedding) == 64

@check
def ollama_models():
    assert MODEL in [m.model for m in ol.list().models] and EMBED in [m.model for m in ol.list().models]
    assert "completion" in ol.show(MODEL).capabilities and "embedding" in ol.show(EMBED).capabilities
    assert MODEL in [m.model for m in ol.ps().models]
    assert ol.generate(model=MODEL).done_reason == "load"  # an empty request loads the model

@check
def ollama_errors():
    e = raises(ollama.ResponseError, lambda: ol.chat(model="nope", messages=user("hi")))
    assert e.status_code == 404 and isinstance(e.error, str) and "nope" in e.error, e.error
    e = raises(ollama.ResponseError, lambda: ollama.Client(host=URL + "/ollama").list())
    assert e.status_code == 401 and isinstance(e.error, str), e.error
    e = raises(ollama.ResponseError, lambda: ol.chat(model=MODEL, messages=user("refuse")))
    assert e.status_code == 400, e
    raises(ollama.ResponseError, lambda: list(ol.chat(model=MODEL, messages=user("refuse"), stream=True)))
    raises(ollama.ResponseError, lambda: ol.pull("x"))
    assert ol.pull(MODEL).status == "success"  # it is here already

def assert_free(when):
    """The node must be free again at once: an answer nobody waits for must not keep it busy."""
    t = time.time()
    assert oa.chat.completions.create(model=MODEL, messages=user("hi")).choices[0].message.content == HELLO
    assert time.time() - t < 4, f"the node was still busy {when}"

failed = 0
for f in CHECKS:
    if ONLY and ONLY not in f.__name__: continue
    t = time.time()
    try: f(); print(f"ok    py {f.__name__} ({time.time() - t:.1f} s)", flush=True)
    except Exception as e:
        failed += 1
        print(f"FAIL  py {f.__name__}: {type(e).__name__}: {str(e)[:400]}", flush=True)
        if ONLY: traceback.print_exc()
print(f"python: {len(CHECKS)} checks, {failed} failed")
sys.exit(1 if failed else 0)
