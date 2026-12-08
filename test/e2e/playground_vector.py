"""Browser assertions shared by the fake-engine vector playground lanes."""
import hashlib
import json
import math
import re
from pathlib import Path
from urllib.parse import parse_qs, quote_plus, urlsplit

from playwright.sync_api import expect

UI = Path(__file__).resolve().parents[2] / "ui/src"
EMBED = "/api/v1/playground/v1/embeddings"
RERANK = "/api/v1/playground/v1/rerank"


def example(kind, locale):
    sample = json.loads((UI / "pages/playground/vectorExamples.json").read_text())[kind]
    return sample["query"][locale], [doc[locale] for doc in sample["documents"].values()]


def fixture_vector(text):
    return [(byte - 127.5) / 128 for byte in hashlib.sha256(text.encode()).digest()[:4]]


def cosine(a, b):
    return sum(x*y for x, y in zip(a, b)) / (math.hypot(*a) * math.hypot(*b))


def operation_response(response, path):
    return urlsplit(response.url).path == path and response.request.method == "POST"


def wire_evidence(response):
    request = response.request
    return {"method": request.method, "path": urlsplit(response.url).path,
            "status": response.status, "model": request.post_data_json["model"]}


def check_scores(page, text, documents, scores):
    grid = page.locator(".playground-vector-grid")
    rows = grid.get_by_role("listitem", include_hidden=True)
    order = sorted(range(len(scores)), key=lambda i: (-scores[i], i))
    expect(rows).to_have_count(len(order))
    expect(rows.nth(2)).to_be_visible()
    expect(rows.nth(3)).to_be_hidden()
    more = grid.locator("summary").filter(has_text=text["moreScores_other"].replace("{{count}}", str(len(scores)-3)))
    more.focus()
    more.press("Enter")
    expect(rows.nth(3)).to_be_visible()
    for rank, i in enumerate(order, 1):
        row = rows.nth(rank-1)
        expect(row.locator("strong")).to_have_text(text["rank"].replace("{{rank}}", str(rank)).replace("{{number}}", str(i+1)))
        expect(row.locator("p")).to_have_text(documents[i])
        score = row.locator("span[title]")
        assert float(score.inner_text().split()[-1]) == float(format(scores[i], ".5g")), (rank, score.inner_text())
        actual = float(score.get_attribute("title"))
        assert math.isclose(actual, scores[i], rel_tol=1e-12, abs_tol=1e-12), (rank, actual, scores[i])
    more.press("Space")
    expect(rows.nth(3)).to_be_hidden()
    return [i + 1 for i in order]


def check_embedding(page, text, locale, model, *, reversed_batch=False):
    grid = page.locator(".playground-vector-grid")
    query, docs = example("embedding", locale)
    expect(grid.get_by_role("textbox", name=text["query"])).to_have_value(query)
    responses = []

    def capture(response):
        if operation_response(response, EMBED):
            responses.append(response)

    page.on("response", capture)
    try:
        grid.get_by_role("button", name=text["search"], exact=True).click()
        order = check_scores(page, text, docs, [cosine(fixture_vector(query), fixture_vector(d)) for d in docs])
    finally:
        page.remove_listener("response", capture)
    assert len(responses) == 2, len(responses)
    for response, inputs in zip(responses, (docs, [query])):
        assert response.status == 200 and response.request.post_data_json == {"model": model, "input": inputs}
        rows = response.json()["data"]
        if reversed_batch:
            assert [r["index"] for r in rows] == list(reversed(range(len(inputs))))
        assert sorted((r["index"], r["embedding"]) for r in rows) == list(enumerate(map(fixture_vector, inputs)))
    page.get_by_text(text["output"], exact=True).click()
    prompt = "GPU inference runs on accelerators"
    grid.get_by_role("textbox", name=text["input"]).fill(prompt)
    with page.expect_response(lambda r: operation_response(r, EMBED)) as sent:
        grid.get_by_role("button", name=text["run"], exact=True).click()
    response = sent.value
    assert response.status == 200 and response.request.post_data_json == {"model": model, "input": prompt}
    raw = response.json()
    assert [r["embedding"] for r in raw["data"]] == [fixture_vector(prompt)]
    expect(grid.locator("pre")).to_be_visible()
    assert json.loads(grid.locator("pre").inner_text()) == raw
    return {"batch_size": len(docs), "document_order": order, "wire": [wire_evidence(r) for r in [*responses, response]]}


def check_rerank(page, text, locale, model, *, dialect="vllm"):
    grid = page.locator(".playground-vector-grid")
    query, docs = example("rerank", locale)
    with page.expect_response(lambda r: operation_response(r, RERANK)) as sent:
        grid.get_by_role("button", name=text["rerankAction"], exact=True).click()
    response = sent.value
    assert response.status == 200 and response.request.post_data_json == {"model": model, "query": query, "documents": docs}
    raw = response.json()
    if dialect == "sglang":
        actual = [(r["index"], r["score"], r["document"]) for r in raw]
    else:
        actual = [(r["index"], r["relevance_score"], r["document"]["text"]) for r in raw["results"]]
    # Use the observed scores as the UI oracle. Verify the wire order and original
    # document identities independently, including a winner outside the first slot.
    indices = [index for index, _, _ in actual]
    assert sorted(indices) == list(range(len(docs))), indices
    assert indices[0] != 0, f"{dialect} fixture must promote a later document: {indices}"
    scores = [0.0] * len(docs)
    for index, score, document in actual:
        assert document == docs[index] and math.isfinite(score), (index, score, document)
        scores[index] = score
    assert indices == sorted(indices, key=lambda i: (-scores[i], i)), actual
    order = check_scores(page, text, docs, scores)
    summary = grid.get_by_text(text["raw"], exact=True)
    expect(grid.locator("pre")).to_be_hidden()
    summary.press("Enter")
    expect(grid.locator("pre")).to_be_visible()
    assert json.loads(grid.locator("pre").inner_text()) == raw
    return {"document_order": order, "dialect": dialect, "wire": [wire_evidence(response)], "raw_response_matches": True}


def check_vector_modes(page, model=None, locale="en"):
    labels = json.loads((UI / "i18n/locales" / locale / "playground.json").read_text())
    model = model or parse_qs(urlsplit(page.url).query).get("model", [None])[0]
    page.locator(".playground-mode .ant-segmented-item").filter(has_text=labels["page"]["vector"]).click()
    expect(page).to_have_url(re.compile(r"/playground/vector\?.*model="))
    selected = parse_qs(urlsplit(page.url).query)["model"][0]
    if model is not None and selected != model:
        # Switching renderer selects its default model. Target the fixture when several are eligible.
        page.locator(".playground-model-select").get_by_role("combobox").press("Enter")
        option = page.locator(".ant-select-dropdown:visible .ant-select-item-option")
        option.filter(has_text=re.compile("^" + re.escape(model) + "$")).click()
        expect(page).to_have_url(re.compile(r"[?&]model=" + re.escape(quote_plus(model)) + r"(?:&|$)"))
        selected = model
    text = labels["vector"]
    embedding = check_embedding(page, text, locale, selected)
    page.get_by_role("radio", name=text["rerank"], exact=True).locator("..").click()
    return {"semantic_search": embedding, "embeddings": "ok", "rerank": check_rerank(page, text, locale, selected)}
