import argparse
import json
import re
import sqlite3
from collections import Counter, defaultdict
from datetime import date, timedelta
from pathlib import Path


CAUSES = {
    'Quota / rate limit': r'quota|usage[_ ]limit|weekly limit|429\b|rate.limit|usage credits|hit your .*limit',
    'Authentication': r'\b401\b|authentication token is expired|authentication required|agent login|unauthorized',
    'Configuration / capability': r'not found|system_file|helper-only|not configured|no such file|invalid model selection|no models loaded|chrome extension is not connected|not supported in antigravity',
    'Network / stream': r'eof|network|connection|dns|reach the api|timeout|timed out|broken pipe',
    'Interrupted (SIGTERM)': r'cancel|exit status 143|terminated',
    'Context capacity': r'context length|initial prompt|context window|too many tokens|exceeds the available context size|exceeds.*context',
    'Local engine error (500)': r'compute error|engine protocol predict.*"code":500',
    'Disk space': r'disk space|no space left',
    'Stream record too large': r'token too long',
    'Other provider error': r'llm error|provider failure',
}


def origin(parent, job, md):
    if job:
        return 'Scheduled'
    if parent:
        return 'Child'
    if (md.get('source') in ('session_action_card', 'producer_session_watch', 'direct_agent_session')
            or md.get('queued_by') or md.get('created_by') not in (None, '', 'user', 'adapter-chrome-extension')):
        return 'Agent'
    return 'User'


def prompt_hash(prompt):
    value = 0x811c9dc5
    raw = prompt.strip().encode('utf-16-le')
    for i in range(0, len(raw), 2):
        value = ((value ^ (raw[i] + 256 * raw[i + 1])) * 0x01000193) & 0xffffffff
    return f'{value:08x}'


def cards(text):
    for block in re.findall(r'```a2gent-session\s*(.*?)```', text or '', re.S):
        try:
            card = json.loads(block)
        except ValueError:
            continue
        if isinstance(card, dict) and isinstance(card.get('prompt'), str) and card.get('title'):
            yield card


def table(headers, rows):
    print('\n' + ' | '.join(headers))
    print(' | '.join(['---'] * len(headers)))
    for row in rows:
        print(' | '.join(map(str, row)))


def session_model(md):
    return (md.get('last_llm_model') or md.get('model')
            or md.get('fallback_active_model') or md.get('routed_model') or '')


def runtime_cost(data):
    cost = data.get('runtime_cost') or {}
    amount = cost.get('total_cost_usd')
    if not isinstance(amount, (float, int)) or amount < 0:
        return None
    return float(amount), cost.get('duration_api_ms') or 0, cost.get('duration_ms') or 0


def turn_amounts(turns):
    previous = None
    for turn_id, model, (total, api_ms, wall_ms) in turns:
        cumulative = previous and total >= previous[0] and api_ms >= previous[1] and api_ms > wall_ms * 1.05
        yield turn_id, model, total - previous[0] if cumulative else total
        previous = (total, api_ms)


def resolve_direct_agent_models(sessions_meta, local_agents_dir):
    if not local_agents_dir or not local_agents_dir.exists():
        return {}, {}, {}
    needed = defaultdict(set)
    links = {}
    for sid, md in sessions_meta.items():
        entries = md.get('docker_child_sessions')
        if not isinstance(entries, list) or not entries:
            continue
        pairs = []
        for entry in reversed(entries):
            if isinstance(entry, dict) and entry.get('agent_name') and entry.get('child_session_id'):
                pair = (entry['agent_name'], entry['child_session_id'])
                needed[pair[0]].add(pair[1])
                pairs.append(pair)
        if pairs:
            links[sid] = pairs
    child_models = {}
    child_turn_models = defaultdict(dict)
    child_costs = defaultdict(list)
    for agent_name, child_ids in needed.items():
        db_path = local_agents_dir / agent_name / 'aagent.db'
        if not db_path.exists():
            continue
        wal_path = local_agents_dir / agent_name / 'aagent.db-wal'
        has_wal = wal_path.exists() and wal_path.stat().st_size > 0
        uri = db_path.resolve().as_uri() + ('?mode=ro' if has_wal else '?mode=ro&immutable=1')
        try:
            cdb = sqlite3.connect(uri, uri=True, timeout=1)
            cdb.execute('PRAGMA query_only=ON')
            placeholders = ','.join('?' * len(child_ids))
            cids_tuple = tuple(child_ids)
            for cid, raw in cdb.execute(f'SELECT id, metadata FROM sessions WHERE id IN ({placeholders})', cids_tuple):
                cmd = json.loads(raw or 'null') or {}
                model = session_model(cmd)
                provider = (cmd.get('last_llm_provider') or cmd.get('fallback_active_provider')
                            or cmd.get('routed_provider') or cmd.get('provider') or '')
                if model:
                    child_models[(agent_name, cid)] = model
                elif provider:
                    child_models[(agent_name, cid)] = f'Unknown ({provider})'
            for cid, mraw in cdb.execute(
                f"SELECT session_id, metadata FROM messages WHERE session_id IN ({placeholders}) AND role='assistant' AND instr(metadata,'runtime_cost')>0 ORDER BY session_id, timestamp, rowid",
                cids_tuple,
            ):
                d = json.loads(mraw or 'null') or {}
                tid = d.get('runtime_turn_id')
                mod = d.get('llm_model') or (d.get('llm_provenance') or {}).get('model') or ''
                if tid and mod:
                    child_turn_models[(agent_name, cid)][tid] = mod
                cost = runtime_cost(d)
                if cost:
                    model = mod or child_models.get((agent_name, cid)) or 'Unknown'
                    child_costs[(agent_name, cid)].append((tid, model, cost))
            cdb.close()
        except sqlite3.Error:
            continue
    resolved_session = {}
    resolved_turns = defaultdict(dict)
    delegated = defaultdict(dict)
    for sid, pairs in links.items():
        if not session_model(sessions_meta[sid]):
            model = next((child_models[pair] for pair in pairs if pair in child_models), '')
            if model:
                resolved_session[sid] = model
        for pair in pairs:
            if pair in child_turn_models:
                resolved_turns[sid].update(child_turn_models[pair])
            delegated[sid][pair] = list(turn_amounts(child_costs.get(pair, [])))
    return resolved_session, resolved_turns, delegated


SESSIONS = '''SELECT s.id, coalesce(p.name,s.project_id,'Unassigned'), s.parent_id,
    s.job_id, s.status, s.metadata FROM sessions s LEFT JOIN projects p ON p.id=s.project_id
    WHERE s.created_at >= ? AND s.created_at < ?'''
MESSAGES = '''SELECT role, metadata, tool_results,
    CASE WHEN ? THEN substr(content,1,1500) WHEN role='assistant' AND instr(content,'```a2gent-session') THEN content END
    FROM messages WHERE session_id=? AND role IN ('assistant','tool') ORDER BY timestamp,rowid'''


COVERAGE = '''SELECT p.name, substr(min(s.created_at),1,10) oldest FROM projects p JOIN sessions s ON s.project_id=p.id
    WHERE p.created_at < ? GROUP BY p.id HAVING oldest > ? AND count(*) >= 20 ORDER BY oldest DESC'''


def report(db, start, end, local_agents_dir):
    projects = defaultdict(Counter)
    failures, calls, errors, costs, delegated_costs = Counter(), Counter(), Counter(), Counter(), Counter()
    model_sessions = Counter()
    offers, closed, linked, executed = set(), set(), set(), set()
    offer_project = {}
    keys = {}
    sessions = db.execute(SESSIONS, (start.isoformat(), (end + timedelta(days=1)).isoformat())).fetchall()
    parsed = [(sid, project, parent, job, status, json.loads(meta or 'null') or {})
              for sid, project, parent, job, status, meta in sessions]
    direct_models, direct_turn_models, delegated = resolve_direct_agent_models({sid: md for sid, _, _, _, _, md in parsed}, local_agents_dir)

    recorded_turns, raw_cost = set(), 0.0
    for sid, project, parent, job, status, md in parsed:
        counts = projects[project]
        counts[origin(parent, job, md)] += 1
        counts['Total'] += 1
        counts['Queued'] += status == 'queued'
        counts['Failed'] += status == 'failed'
        fallback_model = session_model(md) or direct_models.get(sid) or ''
        sid_turns = direct_turn_models.get(sid, {})
        seen = set()
        turn_costs = {}
        last = ''
        ran = False
        msg_models = set()
        for idx, (role, raw, results, content) in enumerate(db.execute(MESSAGES, (status == 'failed', sid))):
            ran = True
            if role == 'assistant':
                last = content or ''
                data = json.loads(raw or 'null') or {}
                turn_id = data.get('runtime_turn_id')
                model = (data.get('llm_model') or (data.get('llm_provenance') or {}).get('model')
                         or (sid_turns.get(turn_id) if turn_id else '')
                         or fallback_model or 'Unknown')
                if model != 'Unknown':
                    msg_models.add(model)
                cost = runtime_cost(data)
                if cost:
                    turn_key = data.get('runtime_turn_id') or f'row-{idx}'
                    prev = turn_costs.get(turn_key)
                    if prev is None or cost[0] > prev[1][0]:
                        turn_costs[turn_key] = (model, cost)
                tools = ((k, v) for k, v in (data.get('runtime_tools') or {}).items()
                         if isinstance(v, dict) and 'is_error' in v)
                for card in cards(content):
                    offer = (sid, prompt_hash(card['prompt']))
                    offer_project[offer] = project
                    (closed if card.get('completed') else offers).add(offer)
            else:
                tools = ((v.get('tool_call_id'), v) for v in (json.loads(results or 'null') or []) if isinstance(v, dict))
            for key, tool in tools:
                if key and key in seen:
                    continue
                seen.add(key)
                name = re.sub(r'^mcp_+a2gent_+', '', tool.get('name') or 'Unknown', flags=re.I)
                calls[name] += 1
                if tool.get('is_error'):
                    errors[name] += 1
                    continue
                info = tool.get('metadata') or {}
                if info.get('kind') == 'session_action_card':
                    card = info['card']
                    offer = (sid, prompt_hash(card['prompt']))
                    offer_project[offer] = project
                    keys[sid, info.get('card_key')] = offer
                    (closed if card.get('completed') else offers).add(offer)
        if turn_costs:
            counts['Priced'] += 1
            recorded_turns.update(turn_costs)
            raw_cost += sum(cost[0] for _, cost in turn_costs.values())
            for _, model, amount in turn_amounts((key, *value) for key, value in turn_costs.items()):
                costs[project, model] += amount
        if ran:
            primary_model = fallback_model or (next(iter(msg_models)) if msg_models else 'Unknown')
            model_sessions[primary_model] += 1
        if status == 'failed':
            cause = next((name for name, pattern in CAUSES.items() if re.search(pattern, last, re.I)), 'Unknown')
            failures[cause] += 1
        if md.get('source') == 'session_action_card':
            source = md.get('source_session_id') or parent
            link = (source, md.get('session_action_prompt_hash'), md.get('session_action_card_key'))
            linked.add(link)
            if ran:
                executed.add(link)

    project_of = {sid: project for sid, project, *_ in parsed}
    seen_children = set()
    for sid, children in delegated.items():
        for pair, turns in children.items():
            if pair in seen_children:
                continue
            seen_children.add(pair)
            for turn_id, model, amount in turns:
                if turn_id not in recorded_turns:
                    delegated_costs[project_of[sid], model] += amount

    def match(links):
        return {keys.get((source, key), (source, prompt)) for source, prompt, key in links}

    offers -= closed
    started = offers & match(executed)
    pending = (offers & match(linked)) - started
    unmatched = offers - started - pending
    print(f'# Sessions created {start} through {end}, local dates, current snapshot')
    print('Origin inferred: Scheduled (job_id) > Child (parent_id) > Agent (action-card/watch/queued_by without parent_id) > User. Queued included. Status is not outcome.')
    gaps = db.execute(COVERAGE, (start.isoformat(), start.isoformat())).fetchall()
    if gaps:
        print('\nWARNING: incomplete history. These projects predate the period but have no sessions before the date shown, so older ones were probably deleted. Do not read totals as a trend.')
        table(['Project', 'Oldest remaining session'], gaps)
    columns = ['User', 'Agent', 'Child', 'Scheduled', 'Total', 'Queued', 'Failed', 'Priced']
    ordered = sorted(projects.items(), key=lambda item: -item[1]['Total'])
    table(['Project'] + columns, ([p] + [c[k] for k in columns] for p, c in ordered + [('All', sum(projects.values(), Counter()))]))
    table(['Last failure signal', 'Failed sessions'], failures.most_common())
    print(f'\n{sum(errors.values())} errors / {sum(calls.values())} recorded outer tool results (including native runtime).')
    table(['Tool', 'Errors', 'Results', 'Rate'], ((n, errors[n], calls[n], f'{errors[n]/calls[n]:.1%}') for n in sorted(calls, key=lambda n: -errors[n])))
    total_costs = costs + delegated_costs
    print(f'\nAPI-equivalent estimate: ${sum(total_costs.values()):,.2f}, not billed spend: ${sum(costs.values()):,.2f} recorded on sessions + ${sum(delegated_costs.values()):,.2f} found only in delegated agent databases.')
    print(f'Cumulative process totals are converted to per-turn deltas (a plain sum of session turns would be ${raw_cost:,.2f}). Only Claude CLI emits runtime_cost; other providers are excluded.')
    table(['Project', 'Model', 'USD', 'Of it delegated'], ((p, m, f'{v:.2f}', f'{delegated_costs[p, m]:.2f}') for (p, m), v in total_costs.most_common()))
    table(['Resolved primary model (all ran sessions)', 'Sessions'], model_sessions.most_common(25))
    print(f'\n{len(offers)} actionable suggestions from cohort (unique source + prompt, excluding marked done): {len(started)} started (assistant/tool evidence), {len(offers-started)} never observed started ({len(pending)} linked without execution, {len(unmatched)} unmatched). Links checked within cohort only.')
    proj_offers = defaultdict(Counter)
    for o in offers:
        proj_offers[offer_project.get(o, 'Unassigned')]['Offered'] += 1
    for o in started:
        proj_offers[offer_project.get(o, 'Unassigned')]['Started'] += 1
    for o in pending:
        proj_offers[offer_project.get(o, 'Unassigned')]['Linked (unstarted)'] += 1
    for o in unmatched:
        proj_offers[offer_project.get(o, 'Unassigned')]['Unmatched'] += 1
    table(
        ['Project', 'Offered', 'Started', 'Start rate', 'Linked (unstarted)', 'Unmatched'],
        ((p, c['Offered'], c['Started'], f"{c['Started']/c['Offered']:.1%}", c['Linked (unstarted)'], c['Unmatched'])
         for p, c in sorted(proj_offers.items(), key=lambda item: -item[1]['Offered']))
    )


def main():
    parser = argparse.ArgumentParser(description='Read-only session cohort insights')
    parser.add_argument('--db', type=Path, default=Path.home() / '.local/share/aagent/aagent.db')
    parser.add_argument('--local-agents-dir', type=Path, default=Path.home() / '.a2gent-data/local-agents')
    parser.add_argument('--start', type=date.fromisoformat)
    parser.add_argument('--end', type=date.fromisoformat, default=date.today())
    args = parser.parse_args()
    start = args.start or args.end - timedelta(days=29)
    if start > args.end:
        parser.error('start must not exceed end')
    db = sqlite3.connect(args.db.resolve().as_uri() + '?mode=ro', uri=True, timeout=1)
    db.execute('PRAGMA query_only=ON')
    report(db, start, args.end, args.local_agents_dir)


if __name__ == '__main__':
    main()
