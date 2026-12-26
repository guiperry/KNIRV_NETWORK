#!/usr/bin/env python3
"""Generate the Command Center MCP client from the MCPEngine OpenAPI contract (T-663).

Usage:
  gen_client.py <openapi.yaml> <out.ts>          write the generated client
  gen_client.py --check <openapi.yaml> <out.ts>  exit 1 if out.ts is stale

Output is deterministic. One exported async function per operationId, all calls
go through BASE ('/svc/mcp'). Do not edit the generated file by hand.
"""
import re
import sys

import yaml

BASE = "/svc/mcp"
METHODS = ("get", "post", "put", "delete", "patch")
TS_TYPE = {"string": "string", "integer": "number", "number": "number", "boolean": "boolean"}


def ts_type(schema):
    if not schema:
        return "unknown"
    if "$ref" in schema:
        return "unknown"
    t = schema.get("type")
    if t in TS_TYPE:
        return TS_TYPE[t]
    if t == "array":
        return "unknown[]"
    if t == "object" and "additionalProperties" in schema:
        return "Record<string, string>" if schema["additionalProperties"].get("type") == "string" else "Record<string, unknown>"
    return "unknown"


def path_params(path, item, op):
    names = re.findall(r"\{(\w+)\}", path)
    return names


def fn_name(op_id):
    return op_id


def render(spec):
    out = []
    out.append("// Code generated from packages/KNIRVCLIENT/pkg/MCPEngine/openapi/mcpengine.openapi.yaml by scripts/mcp_contract/gen_client.py. DO NOT EDIT.")
    out.append(f"// Spec version {spec['info']['version']}. Base path {BASE}.")
    out.append("")
    out.append("export const MCP_BASE = " + repr(BASE).replace("'", '"') + ";")
    out.append("")
    out.append("export type Json = Record<string, unknown> | unknown[] | string | number | boolean | null;")
    out.append("")
    out.append("export class MCPApiError extends Error {")
    out.append("  constructor(public status: number, message: string) {")
    out.append("    super(message);")
    out.append("    this.name = 'MCPApiError';")
    out.append("  }")
    out.append("}")
    out.append("")
    out.append("type Query = Record<string, string | number | boolean | undefined>;")
    out.append("")
    out.append("async function call<T = Json>(method: string, path: string, query?: Query, body?: unknown): Promise<T> {")
    out.append("  let url = MCP_BASE + path;")
    out.append("  if (query) {")
    out.append("    const qs = new URLSearchParams();")
    out.append("    for (const [k, v] of Object.entries(query)) {")
    out.append("      if (v !== undefined) qs.set(k, String(v));")
    out.append("    }")
    out.append("    const s = qs.toString();")
    out.append("    if (s) url += '?' + s;")
    out.append("  }")
    out.append("  const init: RequestInit = { method, credentials: 'include', headers: {} as Record<string, string> };")
    out.append("  if (body !== undefined) {")
    out.append("    (init.headers as Record<string, string>)['Content-Type'] = 'application/json';")
    out.append("    init.body = JSON.stringify(body);")
    out.append("  }")
    out.append("  const res = await fetch(url, init);")
    out.append("  if (!res.ok) {")
    out.append("    let msg = res.statusText;")
    out.append("    try { const j = await res.json(); if (j && typeof j.error === 'string') msg = j.error; } catch { /* keep statusText */ }")
    out.append("    throw new MCPApiError(res.status, msg);")
    out.append("  }")
    out.append("  if (res.status === 204) return undefined as T;")
    out.append("  return (await res.json()) as T;")
    out.append("}")
    out.append("")

    seen = set()
    for path in sorted(spec["paths"]):
        item = spec["paths"][path]
        for m in METHODS:
            if m not in item:
                continue
            op = item[m]
            op_id = op["operationId"]
            if op.get("x-client") == "skip":
                continue
            if op_id in seen:
                raise SystemExit(f"duplicate operationId {op_id}")
            seen.add(op_id)
            params = list(item.get("parameters", [])) + list(op.get("parameters", []))
            resolved = []
            for p in params:
                if "$ref" in p:
                    p = resolve(spec, p["$ref"])
                resolved.append(p)
            pnames = re.findall(r"\{(\w+)\}", path)
            path_args = []
            query_fields = []
            for p in resolved:
                if p.get("in") == "path":
                    path_args.append(p["name"])
                elif p.get("in") == "query":
                    query_fields.append((p["name"], ts_type(p.get("schema")), p.get("required", False)))
            has_body = "requestBody" in op
            sig = []
            for name in pnames:
                sig.append(f"{camel(name)}: string")
            if query_fields:
                fields = ", ".join(
                    f"{q}{'' if req else '?'}: {t}" for (q, t, req) in query_fields
                )
                sig.append(f"query?: {{ {fields} }}")
            if has_body:
                sig.append("body: " + body_type(op))
            args = ", ".join(sig)
            url_expr = "`" + re.sub(r"\{(\w+)\}", lambda mm: "${encodeURIComponent(" + camel(mm.group(1)) + ")}", path) + "`"
            call_args = [f"'{m.upper()}'", url_expr]
            call_args.append("query" if query_fields else "undefined")
            call_args.append("body" if has_body else "undefined")
            summary = op.get("summary", "").replace("*/", "")
            out.append(f"/** {m.upper()} {path} — {summary} */")
            out.append(f"export function {fn_name(op_id)}({args}): Promise<Json> {{")
            out.append(f"  return call({', '.join(call_args)});")
            out.append("}")
            out.append("")
    return "\n".join(out).rstrip() + "\n"


def body_type(op):
    try:
        schema = op["requestBody"]["content"]["application/json"]["schema"]
    except KeyError:
        return "unknown"
    if schema.get("type") == "object" and "additionalProperties" in schema:
        return "Record<string, string>"
    if schema.get("type") == "object" and "properties" in schema:
        fields = []
        for name, prop in schema["properties"].items():
            req = name in schema.get("required", [])
            fields.append(f"{name}{'' if req else '?'}: {ts_type(prop)}")
        return "{ " + ", ".join(fields) + " }"
    return "unknown"


def camel(name):
    parts = re.split(r"[_\-]", name)
    return parts[0] + "".join(p[:1].upper() + p[1:] for p in parts[1:])


def resolve(spec, ref):
    node = spec
    for part in ref.lstrip("#/").split("/"):
        node = node[part]
    return node


def main(argv):
    check = False
    if argv and argv[0] == "--check":
        check = True
        argv = argv[1:]
    if len(argv) != 2:
        print(__doc__)
        return 2
    src, dst = argv
    with open(src, encoding="utf-8") as fh:
        spec = yaml.safe_load(fh)
    text = render(spec)
    if check:
        try:
            with open(dst, encoding="utf-8") as fh:
                cur = fh.read()
        except FileNotFoundError:
            cur = ""
        if cur != text:
            print(f"STALE: {dst} does not match {src}")
            return 1
        print(f"OK: {dst} matches {src}")
        return 0
    with open(dst, "w", encoding="utf-8") as fh:
        fh.write(text)
    print(f"wrote {dst}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
