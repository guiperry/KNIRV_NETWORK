#!/usr/bin/env bash
# lint_ci.sh <workflow.yml>            -- CHECK (CI runs this, no flags).
# lint_ci.sh --regen <workflow.yml>    -- REGENERATE this repo's golden (manual, explicit
#                                         flag; prints the diff and the checksum lines to paste;
#                                         CI never runs it).
#
# Closed-world golden-text lint. The workflow is parsed with PyYAML (python3 -I, a
# SafeLoader that rejects duplicate mapping keys). For the workflow's basename this script
# knows a fixed list of golden steps (SPEC in the embedded Python). ci_golden.json next to
# this script holds, per workflow: the job id (the jobs.<id> key), the workflow-level and
# job-level mappings (minus steps), and the parsed mapping of each golden step.
#
# The check requires:
#   - the golden steps are the FIRST steps of the job, contiguous, in golden order (an extra
#     step cannot sit between two golden steps, nor before the first one);
#   - each golden step's parsed mapping equals the golden (YAML comments and CRLF/BOM are not
#     part of the parsed text; any change to run text, if:, continue-on-error, env, shell,
#     uses: name/version/case, keys, or with: values is a mismatch and prints a diff);
#   - NO step may follow the last golden step: the job ends with its golden steps. A new
#     step is added only as a golden step (through --regen and a reviewed golden diff), so
#     no free tail can read secrets, pipe a download into a shell, or clone by hand;
#   - every checkout-like step (uses containing "checkout", any case) is a golden step and
#     the checkout count matches the golden;
#   - lint_ci.sh runs first and the self-test second (golden steps 3 and 4 of each workflow);
#   - no if: or continue-on-error: on the job or on any golden step;
#   - the job id, the workflow-level mapping and the job-level mapping equal the golden ones;
#   - CHECKER PINS: the lint step's run text carries three sha256 lines (lint_ci.sh,
#     lint_ci_selftest.sh, ci_golden.json). The two script hashes must equal the files on
#     disk and are also literal in the golden. The golden's own hash cannot be stored in the
#     golden (a file cannot hold its own hash), so its line is a placeholder in the golden and
#     the live value is checked against the file on disk.
#   - CODEOWNERS: .github/CODEOWNERS (one level above this directory) has an active (not
#     commented) owner rule for /.github/scripts/, /.github/workflows/ and /.github/CODEOWNERS.
#     Checked on every lint run, not on --regen. The file must exist; the rule text is checked,
#     not GitHub's branch protection (that is an owner setting, not a file).
# Exit: 0 pass (or regen done), 1 a rule failed, 2 usage, PyYAML missing, golden missing.
#
# WHAT THIS LINT CANNOT DO (plain statement): a CI lint cannot prove workflow semantics.
# It does not run the workflow, does not know what GitHub does with a given key, and does
# not check that a test is effective. It pins the reviewed text of the critical steps and the
# checker's own bytes (change control), nothing more.
#
# CHANGE CONTROL (chicken and egg, honest): changing lint_ci.sh, lint_ci_selftest.sh, or
# ci_golden.json needs one reviewed commit that (1) runs --regen, (2) pastes the printed
# checksum lines into the lint step of the workflow, and (3) keeps the golden. A
# script-only edit fails CI (the pinned hash no longer matches). A golden-only edit fails CI
# (the pinned hash of ci_golden.json no longer matches). The review object is the workflow
# lint-step hunk plus the golden diff that --regen prints.
#
# A byte-identical copy of this script lives in each KNIRV repo's .github/scripts/.
# Each repo has its own ci_golden.json covering only that repo's workflow.
# Offline, no secrets.
set -u

here=$(cd "$(dirname "$0")" && pwd) || exit 2
regen=0
if [ "${1:-}" = "--regen" ]; then
  regen=1
  shift
fi
f="${1:-}"
if [ -z "$f" ] || [ ! -f "$f" ]; then
  echo "FAIL usage: lint_ci.sh [--regen] <workflow.yml> (file not found: ${f:-<none>})" >&2
  exit 2
fi
if ! python3 -I -c 'import yaml' >/dev/null 2>&1; then
  echo "FAIL PyYAML missing: 'python3 -I -c \"import yaml\"' failed. Install PyYAML (e.g. python3-yaml); the lint does not skip." >&2
  exit 2
fi

python3 -I - "$regen" "$f" "$here/ci_golden.json" <<'PY'
import difflib
import hashlib
import json
import os
import re
import sys

import yaml

regen = sys.argv[1] == '1'
path = sys.argv[2]
golden_path = sys.argv[3]
here = os.path.dirname(golden_path)
base = os.path.basename(path)
TOKEN = '${{ secrets.KNIRV_NETWORK_READ_TOKEN || github.token }}'
GOLDEN_PH = '<GOLDEN_SHA256>'
# sha256sum-format line in the lint step: "<64 hex>  <path>/.github/scripts/<name>"
PIN_LINE = re.compile(r'^([0-9a-f]{64})  (\S*\.github/scripts/(lint_ci\.sh|lint_ci_selftest\.sh|ci_golden\.json))$')
PIN_NAMES = ('lint_ci.sh', 'lint_ci_selftest.sh', 'ci_golden.json')
errs = []


def sha_file(p):
    with open(p, 'rb') as fh:
        return hashlib.sha256(fh.read()).hexdigest()


class StrictLoader(yaml.SafeLoader):
    """SafeLoader that refuses duplicate mapping keys (PyYAML otherwise keeps the last)."""


def _no_duplicate_keys(loader, node, deep=False):
    seen = set()
    for k_node, _v in node.value:
        if k_node.tag == 'tag:yaml.org,2002:merge':
            continue
        key = loader.construct_object(k_node, deep=True)
        if key in seen:
            raise yaml.constructor.ConstructorError(
                None, None, 'duplicate mapping key %r' % (key,), k_node.start_mark)
        seen.add(key)
    return yaml.constructor.SafeConstructor.construct_mapping(loader, node, deep=deep)


StrictLoader.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, _no_duplicate_keys)


def run_of(s):
    v = s.get('run')
    return v if isinstance(v, str) else ''


def uses_of(s):
    v = s.get('uses')
    return v if isinstance(v, str) else ''


def name_of(s):
    v = s.get('name')
    return v if isinstance(v, str) else ''


def is_checkout(s):
    return 'checkout' in uses_of(s).lower()


def label(i, s):
    return 'step %d (%s)' % (i + 1, name_of(s) or uses_of(s) or 'unnamed')


LINT_RE = re.compile(r'^bash \S*\.github/scripts/lint_ci\.sh ', re.M)
SELFTEST_RE = re.compile(r'^bash \S*\.github/scripts/lint_ci_selftest\.sh\s*$', re.M)
# Name of the SDK core build step (knirvserver-tests.yml). Golden position: after the toolchain
# (which carries the wasm32-wasip1 target), before make (verify-sdk-core reads its output) and
# before the presence guard.
WASM_NAME = 'build SDK core knirv_core.wasm (CI build; digest must equal the SDK stamp)'

# Golden steps per workflow basename, in order. (golden id, predicate); None = a checkout.
# Checkouts are matched by order among all checkout-like steps.
SPEC = {
    'knirvserver-tests.yml': {
        'order': [
            ('checkout#1', None),
            ('checkout#2', None),
            ('lint', lambda s: LINT_RE.search(run_of(s)) is not None),
            ('selftest', lambda s: SELFTEST_RE.search(run_of(s)) is not None),
            ('setup-go', lambda s: uses_of(s).lower().startswith('actions/setup-go')),
            ('rust', lambda s: uses_of(s).startswith('dtolnay/rust-toolchain')),
            ('wasm', lambda s: name_of(s) == WASM_NAME),
            ('make', lambda s: 'make validation-chain-build' in run_of(s)),
            ('guard', lambda s: name_of(s).startswith('presence guard')),
            ('vet', lambda s: name_of(s) == 'go vet (launcher)'),
            ('gotest', lambda s: name_of(s) == 'go test (launcher, gateway link required)'),
        ],
    },
    'advisoryingest-race.yml': {
        'order': [
            ('checkout#1', None),
            ('lint', lambda s: LINT_RE.search(run_of(s)) is not None),
            ('selftest', lambda s: SELFTEST_RE.search(run_of(s)) is not None),
            ('checkout#2', None),
            ('setup-go', lambda s: uses_of(s).lower().startswith('actions/setup-go')),
            ('gofmt', lambda s: name_of(s) == 'gofmt'),
            ('vet', lambda s: name_of(s) == 'go vet'),
            ('gotest', lambda s: name_of(s) == 'go test -race'),
        ],
    },
}


def pin_form(run, refresh):
    """Golden form of a run text: the ci_golden line becomes a placeholder; with refresh the
    lint/selftest lines are rewritten from the files on disk (used by --regen only)."""
    out = []
    for line in run.split('\n'):
        m = PIN_LINE.match(line)
        if m:
            if m.group(3) == 'ci_golden.json':
                line = GOLDEN_PH + '  ' + m.group(2)
            elif refresh:
                line = sha_file(os.path.join(here, m.group(3))) + '  ' + m.group(2)
        out.append(line)
    return '\n'.join(out)


def pin_step(step, refresh):
    s = dict(step)
    if isinstance(s.get('run'), str):
        s['run'] = pin_form(s['run'], refresh)
    return s


def check_pins(run):
    """Live checksum lines of the lint step must match the files on disk."""
    out = []
    found = [m for m in (PIN_LINE.match(ln) for ln in run.split('\n')) if m]
    names = sorted(m.group(3) for m in found)
    if names != sorted(PIN_NAMES):
        out.append('lint step must carry exactly one sha256 line each for lint_ci.sh, '
                   'lint_ci_selftest.sh and ci_golden.json (found %r)' % names)
        return out
    for m in found:
        name, live = m.group(3), m.group(1)
        if name == 'ci_golden.json':
            want_path = golden_path
        else:
            want_path = os.path.join(here, name)
        if not os.path.exists(want_path):
            out.append('checker file %s missing next to lint_ci.sh' % name)
            continue
        want = sha_file(want_path)
        if live != want:
            out.append('checksum pinned in the lint step for %s is %s but the file is %s: the checker '
                       'changed without the pinned step (run --regen, then paste its lines)'
                       % (name, live[:16], want[:16]))
    return out


def norm(v):
    if isinstance(v, dict):
        # PyYAML (YAML 1.1) reads the bare key on: as boolean True; name it back.
        return {('on' if k is True else str(k)): norm(x) for k, x in v.items()}
    if isinstance(v, list):
        return [norm(x) for x in v]
    return v


def canon(v):
    return json.dumps(norm(v), sort_keys=True, ensure_ascii=False, indent=1)


def diff(golden_v, live_v):
    return list(difflib.unified_diff(canon(golden_v).splitlines(), canon(live_v).splitlines(),
                                     'golden', 'live', lineterm='', n=2))


def walk_strings(node):
    if isinstance(node, dict):
        for v in node.values():
            yield from walk_strings(v)
    elif isinstance(node, list):
        for v in node:
            yield from walk_strings(v)
    elif isinstance(node, str):
        yield node


def analyze(doc, spec):
    """Return (problems, info). info holds the job id, the workflow/job mappings and steps."""
    problems = []
    if not isinstance(doc, dict) or not isinstance(doc.get('jobs'), dict) or len(doc['jobs']) != 1:
        return ['expected exactly one job under jobs:'], None
    job_id, job = next(iter(doc['jobs'].items()))
    steps = job.get('steps') if isinstance(job, dict) else None
    if not isinstance(steps, list) or not steps:
        return ['job has no steps'], None

    for key in ('if', 'continue-on-error'):
        if key in job:
            problems.append('job-level %s: is not allowed on the job' % key)
    for s in walk_strings(doc):
        if 'github.token' in s and s != TOKEN:
            problems.append('github.token used outside the required expression (found %r)' % s.strip()[:90])

    pos = {}
    cos_live = [i for i, s in enumerate(steps) if is_checkout(s)]
    n_co = sum(1 for _gid, pred in spec['order'] if pred is None)
    if len(cos_live) != n_co:
        problems.append('expected %d checkout step(s) (all golden), found %d' % (n_co, len(cos_live)))
    k = 0
    for gid, pred in spec['order']:
        if pred is None:
            if k < len(cos_live):
                pos[gid] = cos_live[k]
            k += 1
            continue
        cands = [i for i, s in enumerate(steps) if not is_checkout(s) and pred(s)]
        if len(cands) != 1:
            problems.append('golden step %r: found %d matching steps, need exactly 1 '
                            '(removed, renamed, duplicated, or a decoy)' % (gid, len(cands)))
        else:
            pos[gid] = cands[0]

    # The golden steps are the first N steps, contiguous and in golden order.
    for i, (gid, _pred) in enumerate(spec['order']):
        if gid in pos and pos[gid] != i:
            problems.append('golden step %r is step %d, must be step %d: golden steps must be '
                            'contiguous from the first step, in golden order (no step may sit '
                            'between them)' % (gid, pos[gid] + 1, i + 1))
    for gid in pos:
        s = steps[pos[gid]]
        if 'if' in s or 'continue-on-error' in s:
            problems.append('golden step %r: if: and continue-on-error: are not allowed' % gid)

    n = len(spec['order'])
    for i in range(n, len(steps)):
        problems.append('%s: no step may follow the last golden step (the job must end with its golden '
                        'steps; a new step is added as a golden step through --regen)' % label(i, steps[i]))

    wf = {k2: v for k2, v in doc.items() if k2 != 'jobs'}
    jb = {k2: v for k2, v in job.items() if k2 != 'steps'}
    return problems, {'steps': steps, 'pos': pos, 'wf': wf, 'job': jb, 'job_id': job_id}


raw_bytes = open(path, 'rb').read()
try:
    text = raw_bytes.decode('utf-8-sig').replace('\r\n', '\n')
    doc = yaml.load(text, Loader=StrictLoader)
except Exception as e:  # the workflow must parse, with no duplicate keys
    errs.append('YAML does not parse or has duplicate keys (%s: %s); GitHub would reject or misread it'
                % (type(e).__name__, str(e).splitlines()[0] if str(e) else ''))
    doc = None

if doc is not None and base not in SPEC:
    errs.append('no critical-step rule set for this workflow file name (%s)' % base)
elif doc is not None:
    spec = SPEC[base]
    problems, info = analyze(doc, spec)
    errs.extend(problems)

    if info is not None and regen and not problems:
        steps_out = []
        for gid, _ in spec['order']:
            st = norm(info['steps'][info['pos'][gid]])
            if gid == 'lint':
                st = pin_step(st, True)
            steps_out.append({'id': gid, 'step': st})
        new_sec = {
            'job': norm(info['job']),
            'job_id': info['job_id'],
            'steps': steps_out,
            'workflow': norm(info['wf']),
        }
        data = {}
        if os.path.exists(golden_path):
            with open(golden_path, encoding='utf-8') as fh:
                data = json.load(fh)
        old_sec = data.get(base)
        changed = old_sec is None or canon(old_sec) != canon(new_sec)
        if old_sec is None:
            print('REGEN %s: no golden section yet; creating it. Review this as a new baseline:' % base)
            for ln in diff({}, new_sec):
                print(ln)
        elif not changed:
            print('REGEN %s: golden unchanged (file not rewritten)' % base)
        else:
            print('REGEN %s: golden changes (review each line):' % base)
            for ln in diff(old_sec, new_sec):
                print(ln)
        if changed:
            data[base] = new_sec
            with open(golden_path, 'w', encoding='utf-8', newline='\n') as fh:
                fh.write(json.dumps(data, indent=2, sort_keys=True, ensure_ascii=False) + '\n')
            print('REGEN wrote %s (section %s)' % (golden_path, base))
        lint_run = info['steps'][info['pos']['lint']].get('run', '')
        m = re.search(r'^bash (\S*)\.github/scripts/lint_ci\.sh ', lint_run, re.M)
        prefix = m.group(1) if m else ''
        print('PASTE these three lines into the lint step run text of %s (replacing its sha256 lines):' % base)
        for name in PIN_NAMES:
            p = golden_path if name == 'ci_golden.json' else os.path.join(here, name)
            print('%s  %s.github/scripts/%s' % (sha_file(p), prefix, name))
        sys.exit(0)

    if info is not None and not problems:
        golden = None
        if not os.path.exists(golden_path):
            errs.append('ci_golden.json missing next to lint_ci.sh; the golden is required (see --regen)')
        else:
            with open(golden_path, encoding='utf-8') as fh:
                golden = json.load(fh).get(base)
            if golden is None:
                errs.append('ci_golden.json has no section for %s (see --regen)' % base)
        if golden is not None:
            ids = [g['id'] for g in golden['steps']]
            if ids != [gid for gid, _ in spec['order']]:
                errs.append('golden step list %r does not match the rule set %r'
                            % (ids, [gid for gid, _ in spec['order']]))
            if golden.get('job_id') != info['job_id']:
                errs.append('job id %r differs from the golden job id %r (jobs.<id> is pinned)'
                            % (info['job_id'], golden.get('job_id')))
            if canon(golden['workflow']) != canon(norm(info['wf'])):
                errs.extend(['workflow-level mapping differs from golden'] + ['    ' + ln for ln in
                             diff(golden['workflow'], norm(info['wf']))])
            if canon(golden['job']) != canon(norm(info['job'])):
                errs.extend(['job-level mapping (minus steps) differs from golden'] + ['    ' + ln for ln in
                             diff(golden['job'], norm(info['job']))])
            for g in golden['steps']:
                gid = g['id']
                if gid not in info['pos']:
                    continue  # already reported by analyze()
                live = info['steps'][info['pos'][gid]]
                g_form = pin_step(g['step'], False)
                l_form = norm(pin_step(live, False))
                if canon(g_form) != canon(l_form):
                    errs.append('golden step %r differs from the live step:' % gid)
                    errs.extend('    ' + ln for ln in diff(g_form, l_form))
        if 'lint' in info['pos'] and os.path.exists(golden_path):
            errs.extend(check_pins(info['steps'][info['pos']['lint']].get('run', '')))

# CODEOWNERS rule (owner review of the CI checker and the workflows). Not checked on --regen.
CO_PATHS = ('/.github/scripts/', '/.github/workflows/', '/.github/CODEOWNERS')
if not regen:
    co_file = os.path.join(here, '..', 'CODEOWNERS')
    if not os.path.isfile(co_file):
        errs.append('.github/CODEOWNERS is missing: no code owner review rule for the CI checker and workflows')
    else:
        owned = set()
        with open(co_file, encoding='utf-8') as fh:
            for ln in fh:
                parts = ln.split()
                if parts and not parts[0].startswith('#') and any(p.startswith('@') for p in parts[1:]):
                    owned.add(parts[0])
        for p in CO_PATHS:
            if p not in owned:
                errs.append('.github/CODEOWNERS has no active owner rule for %s (missing, removed, or commented out)' % p)

if errs:
    for e in errs:
        for i, ln in enumerate(str(e).splitlines() or ['']):
            print(('FAIL [%s] ' % base if i == 0 else '') + ln, file=sys.stderr)
    print('FAILED %s' % base, file=sys.stderr)
    sys.exit(1)
print('PASS %s' % base)
PY
exit $?
