#!/usr/bin/env python3
from __future__ import annotations

import argparse
import json
import re
import subprocess
import sys
from dataclasses import dataclass
from typing import Any
from urllib.parse import quote

CODEX_OK_LABEL = "🤖 codex: ok"
CODEX_NEEDS_WORK_LABEL = "🤖 codex: needs work"
LEGACY_CODEX_LABELS = {"🤖 codex-ok"}
CODEX_REVIEW_AUTHORS = {"chatgpt-codex-connector", "chatgpt-codex-connector[bot]", "openai-codex", "openai-codex[bot]"}
CODEX_CLEAN_RE = re.compile(r"(didn['’]t find any major issues|no major issues found|no major issues)", re.IGNORECASE)
CODEX_FINDING_RE = re.compile(r"(?:\bP[0-3]\s+Badge\b|badge/P[0-3]-|(?m:(?:^|\n)\s*(?:\*\*)?(?:\[P[0-3]\]|P[0-3]\b)))")
SUCCESS_CHECK_STATES = {"SUCCESS", "NEUTRAL", "SKIPPED"}
FAIL_CHECK_STATES = {"ACTION_REQUIRED", "CANCELLED", "ERROR", "FAILURE", "STALE", "TIMED_OUT"}
PENDING_CHECK_STATES = {"EXPECTED", "IN_PROGRESS", "PENDING", "QUEUED", "REQUESTED", "WAITING"}
UNMERGEABLE_STATES = {"DIRTY", "BLOCKED"}
REQUIRED_CHECKS_BY_REPO = {
    "Soju06/codex-lb": frozenset({
        "Frontend lint (eslint)", "Frontend type check (tsc)", "Frontend tests (vitest + coverage)",
        "Frontend build (vite)", "Lint (ruff)", "Type check (ty)", "Tests (pytest, unit)",
        "Tests (pytest, integration-core)", "Tests (pytest, integration-bridge)", "Tests (pytest, e2e)",
        "Tests (pytest, PostgreSQL)", "Migration check (alembic)", "Migration check (alembic, PostgreSQL)",
        "Package (build)", "Docker build", "Helm lint + template + kubeconform", "Helm smoke install (kind)",
        "CI Required",
    }),
}

PR_TIMELINE_QUERY = """
query($owner: String!, $name: String!, $number: Int!, $before: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      headRefOid
      commits(last: 1) { nodes { commit { oid } } }
      timelineItems(last: 100, before: $before, itemTypes: [PULL_REQUEST_COMMIT, ISSUE_COMMENT, PULL_REQUEST_REVIEW, HEAD_REF_FORCE_PUSHED_EVENT]) {
        pageInfo { hasPreviousPage startCursor }
        nodes {
          __typename
          ... on PullRequestCommit { commit { oid } }
          ... on HeadRefForcePushedEvent { afterCommit { oid } }
          ... on IssueComment { author { login } bodyText createdAt url reactions(first: 100) { nodes { content createdAt user { login } } } }
          ... on PullRequestReview { databaseId author { login } bodyText submittedAt url commit { oid } }
        }
      }
    }
  }
}
"""

PR_REVIEW_THREADS_QUERY = """
query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviewThreads(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes {
          isResolved isOutdated
          comments(first: 20) {
            nodes { author { login } body url commit { oid } originalCommit { oid } }
          }
        }
      }
    }
  }
}
"""


class GhError(RuntimeError):
    pass


@dataclass(frozen=True)
class SyncDecision:
    repo: str
    number: int
    head_sha: str
    has_ok_label: bool
    wants_ok_label: bool
    ok_action: str
    has_needs_work_label: bool
    wants_needs_work_label: bool
    needs_work_action: str
    legacy_labels: frozenset[str]
    reason: str
    review_url: str | None
    review_state: str
    checks_state: str
    merge_state: str
    trigger_codex_review: bool
    approve_workflow_run_ids: tuple[int, ...]


def run_gh(args: list[str], *, input_json: Any | None = None, timeout_seconds: int = 30) -> Any:
    command = ["gh", *args]
    input_text = json.dumps(input_json) if input_json is not None else None
    try:
        proc = subprocess.run(command, check=False, input=input_text, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, timeout=timeout_seconds)
    except subprocess.TimeoutExpired as exc:
        raise GhError(f"{' '.join(command)}: timed out after {timeout_seconds}s") from exc
    if proc.returncode != 0:
        raise GhError(f"{' '.join(command)}: {proc.stderr.strip() or proc.stdout.strip()}")
    text = proc.stdout.strip()
    return json.loads(text) if text else None


def gh_api(path: str, *, method: str = "GET", input_json: Any | None = None) -> Any:
    if not path.startswith("/"):
        path = f"/{path}"
    args = ["api", "--method", method, path] + (["--input", "-"] if input_json is not None else [])
    return run_gh(args, input_json=input_json)


def graphql(query: str, **fields: object) -> dict[str, Any]:
    args = ["api", "graphql", "-f", f"query={query}"]
    for key, value in fields.items():
        args.extend(["-F", f"{key}={value}"])
    payload = run_gh(args)
    if not isinstance(payload, dict):
        raise GhError("gh api graphql returned a non-object payload")
    return payload


def paged_api(path: str) -> list[dict[str, Any]]:
    page, items, sep = 1, [], ("&" if "?" in path else "?")
    while True:
        payload = gh_api(f"{path}{sep}per_page=100&page={page}")
        if not payload:
            return items
        if isinstance(payload, dict):
            page_items = next((payload[k] for k in ("items", "check_runs", "workflow_runs") if k in payload), None)
        else:
            page_items = payload
        if not isinstance(page_items, list):
            raise GhError(f"{path}: expected list payload, got {type(payload).__name__}")
        items.extend(item for item in page_items if isinstance(item, dict))
        if len(page_items) < 100:
            return items
        page += 1


def repo_path(repo: str) -> str:
    parts = repo.strip().split("/")
    if len(parts) != 2 or not all(parts):
        raise ValueError(f"repo must be owner/name, got {repo!r}")
    return f"{parts[0]}/{parts[1]}"


def list_open_pr_numbers(repo: str) -> list[int]:
    return [int(pr["number"]) for pr in paged_api(f"/repos/{repo}/pulls?state=open") if isinstance(pr.get("number"), int)]


def issue_label_names(repo: str, number: int) -> set[str]:
    return {str(lbl.get("name")) for lbl in paged_api(f"/repos/{repo}/issues/{number}/labels") if isinstance(lbl.get("name"), str)}


def _nested_str(node: dict[str, Any], key: str, subkey: str) -> str | None:
    sub = node.get(key)
    val = sub.get(subkey) if isinstance(sub, dict) else None
    return val if isinstance(val, str) else None


def author_login(item: dict[str, Any]) -> str:
    return _nested_str(item, "user", "login") or ""


def node_author_login(node: dict[str, Any]) -> str:
    login = _nested_str(node, "author", "login")
    return login if login is not None else author_login(node)


def reaction_user_login(node: dict[str, Any]) -> str:
    return author_login(node)


def is_clean_codex_body(body: object) -> bool:
    return isinstance(body, str) and CODEX_CLEAN_RE.search(body) is not None


def is_needs_work_codex_body(body: object) -> bool:
    return isinstance(body, str) and CODEX_FINDING_RE.search(body) is not None


def body_mentions_head(body: object, head_sha: str) -> bool:
    return isinstance(body, str) and (head_sha in body or head_sha[:12] in body or head_sha[:8] in body)


def review_node_commit_oid(node: dict[str, Any]) -> str | None:
    return _nested_str(node, "commit", "oid")


def review_node_database_id(node: dict[str, Any]) -> int | None:
    value = node.get("databaseId")
    return value if isinstance(value, int) else None


def node_body(node: dict[str, Any]) -> str:
    body = node.get("bodyText")
    return body if isinstance(body, str) else (node.get("body") if isinstance(node.get("body"), str) else "")


def node_url(node: dict[str, Any]) -> str | None:
    url = node.get("url") or node.get("html_url")
    return str(url) if isinstance(url, str) else None


def is_timeline_codex_author(node: dict[str, Any], allowed: set[str]) -> bool:
    return node_author_login(node) in allowed


def is_codex_review_request_comment(node: dict[str, Any]) -> bool:
    return node.get("__typename") == "IssueComment" and node_body(node).strip().casefold() == "@codex review"


def codex_request_reaction_state(node: dict[str, Any], *, allowed_authors: set[str]) -> str:
    if not is_codex_review_request_comment(node):
        return "none"
    reactions = node.get("reactions")
    reaction_nodes = reactions.get("nodes") if isinstance(reactions, dict) else []
    if not isinstance(reaction_nodes, list):
        return "none"
    state = "none"
    for reaction in reaction_nodes:
        if not isinstance(reaction, dict) or reaction_user_login(reaction) not in allowed_authors:
            continue
        content = str(reaction.get("content") or "").upper()
        if content in {"THUMBS_UP", "+1"}:
            state = "clean"
        elif content == "EYES" and state == "none":
            state = "pending"
    return state


def timeline_head_oid(node: dict[str, Any]) -> str | None:
    typename = node.get("__typename")
    if typename == "PullRequestCommit":
        return _nested_str(node, "commit", "oid")
    if typename == "HeadRefForcePushedEvent":
        return _nested_str(node, "afterCommit", "oid")
    return None


def timeline_node_timestamp(node: dict[str, Any]) -> str | None:
    return next((v for k in ("createdAt", "submittedAt", "committedDate") if isinstance(v := node.get(k), str) and v), None)


def _iter_unresolved_thread_comments(repo: str, number: int) -> list[dict[str, Any]]:
    owner, name = repo.split("/", 1)
    after: str | None = None
    comments_out: list[dict[str, Any]] = []
    while True:
        fields: dict[str, object] = {"owner": owner, "name": name, "number": number}
        if after is not None:
            fields["after"] = after
        pr = graphql(PR_REVIEW_THREADS_QUERY, **fields).get("data", {}).get("repository", {}).get("pullRequest")
        if not isinstance(pr, dict):
            raise GhError(f"{repo}#{number}: GraphQL did not return a pull request")
        threads = pr.get("reviewThreads")
        if not isinstance(threads, dict):
            raise GhError(f"{repo}#{number}: GraphQL did not return review threads")
        nodes = threads.get("nodes", [])
        if not isinstance(nodes, list):
            raise GhError(f"{repo}#{number}: GraphQL did not return review thread nodes")
        for thread in nodes:
            if not isinstance(thread, dict) or thread.get("isResolved") or thread.get("isOutdated"):
                continue
            comment_nodes = (thread.get("comments") or {}).get("nodes") if isinstance(thread.get("comments"), dict) else []
            if isinstance(comment_nodes, list):
                comments_out.extend(c for c in comment_nodes if isinstance(c, dict))
        page_info = threads.get("pageInfo")
        end_cursor = page_info.get("endCursor") if isinstance(page_info, dict) and page_info.get("hasNextPage") else None
        if not isinstance(end_cursor, str) or not end_cursor:
            break
        after = end_cursor
    return comments_out


def unresolved_review_comment_urls(repo: str, number: int) -> set[str]:
    return {url for c in _iter_unresolved_thread_comments(repo, number) if isinstance(url := c.get("url"), str)}


def pull_review_comment_nodes(repo: str, number: int, *, head_sha: str) -> list[dict[str, Any]]:
    comments = paged_api(f"/repos/{repo}/pulls/{number}/comments")
    unresolved_urls = unresolved_review_comment_urls(repo, number)
    nodes: list[dict[str, Any]] = []
    for comment in comments:
        body = comment.get("body")
        if not isinstance(body, str):
            continue
        commit_id, original_commit_id = comment.get("commit_id"), comment.get("original_commit_id")
        original_matches = original_commit_id == head_sha
        if commit_id != head_sha and not original_matches and not body_mentions_head(body, head_sha):
            continue
        effective_commit_id = original_commit_id if original_matches else commit_id
        effective_review_id = comment.get("pull_request_review_id") if original_matches else None
        html_url = comment.get("html_url") or comment.get("url")
        if is_needs_work_codex_body(body) and html_url not in unresolved_urls:
            continue
        login = _nested_str(comment, "user", "login")
        nodes.append({
            "__typename": "PullRequestReviewComment",
            "author": {"login": login} if login is not None else None,
            "bodyText": body,
            "createdAt": comment.get("created_at"),
            "url": html_url,
            "commit": {"oid": effective_commit_id} if isinstance(effective_commit_id, str) else None,
            "pullRequestReviewDatabaseId": effective_review_id if isinstance(effective_review_id, int) else None,
        })
    return nodes


def merge_review_comment_nodes(timeline_nodes: list[dict[str, Any]], comment_nodes: list[dict[str, Any]]) -> list[dict[str, Any]]:
    if not comment_nodes:
        return timeline_nodes
    comments_by_review_id: dict[int, list[dict[str, Any]]] = {}
    unplaced: list[dict[str, Any]] = []
    for node in comment_nodes:
        review_id = node.get("pullRequestReviewDatabaseId")
        if isinstance(review_id, int):
            comments_by_review_id.setdefault(review_id, []).append(node)
        else:
            unplaced.append(node)
    merged: list[dict[str, Any]] = []
    placed_ids: set[int] = set()
    for node in timeline_nodes:
        merged.append(node)
        review_id = review_node_database_id(node) if node.get("__typename") == "PullRequestReview" else None
        if review_id is None:
            continue
        for comment in comments_by_review_id.get(review_id, []):
            merged.append(comment)
            placed_ids.add(id(comment))
    for node in comment_nodes:
        if id(node) not in placed_ids and node not in unplaced:
            unplaced.append(node)
    for node in unplaced:
        timestamp = timeline_node_timestamp(node)
        if timestamp is None:
            merged.append(node)
            continue
        insert_at = next(
            (i for i, cand in enumerate(merged) if (ct := timeline_node_timestamp(cand)) is not None and ct > timestamp),
            len(merged),
        )
        merged.insert(insert_at, node)
    return merged


def _after_head_nodes(timeline_nodes: list[dict[str, Any]], head_sha: str) -> list[dict[str, Any]]:
    head_index = max((i for i, node in enumerate(timeline_nodes) if timeline_head_oid(node) == head_sha), default=None)
    return [] if head_index is None else timeline_nodes[head_index + 1 :]


def _review_matches_head(node: dict[str, Any], head_sha: str) -> bool:
    return review_node_commit_oid(node) == head_sha or body_mentions_head(node_body(node), head_sha)


def find_current_head_codex_review_state(
    timeline_nodes: list[dict[str, Any]], *, head_sha: str, allowed_authors: set[str]
) -> tuple[str, dict[str, Any] | None]:
    latest_state, latest_node = "none", None
    for node in _after_head_nodes(timeline_nodes, head_sha):
        reaction_state = codex_request_reaction_state(node, allowed_authors=allowed_authors)
        if reaction_state == "clean":
            latest_state, latest_node = "clean", node
            continue
        if reaction_state == "pending" and latest_state == "none":
            latest_state, latest_node = "pending", node
            continue
        if not is_timeline_codex_author(node, allowed_authors):
            continue
        typename = node.get("__typename")
        if typename in {"PullRequestReview", "PullRequestReviewComment"}:
            if not _review_matches_head(node, head_sha):
                continue
            if is_needs_work_codex_body(node_body(node)):
                latest_state, latest_node = "needs_work", node
            elif typename == "PullRequestReview":
                latest_state, latest_node = "clean", node
        elif typename == "IssueComment" and is_clean_codex_body(node_body(node)):
            latest_state, latest_node = "clean", node
    return latest_state, latest_node


def find_current_head_clean_review(
    timeline_nodes: list[dict[str, Any]], *, head_sha: str, allowed_authors: set[str]
) -> dict[str, Any] | None:
    state, node = find_current_head_codex_review_state(timeline_nodes, head_sha=head_sha, allowed_authors=allowed_authors)
    return node if state == "clean" else None


def has_codex_news_after_current_head(timeline_nodes: list[dict[str, Any]], *, head_sha: str, allowed_authors: set[str]) -> bool:
    for node in _after_head_nodes(timeline_nodes, head_sha):
        if is_codex_review_request_comment(node):
            return True
        if not is_timeline_codex_author(node, allowed_authors):
            continue
        typename = node.get("__typename")
        if typename in {"PullRequestReview", "PullRequestReviewComment"} and _review_matches_head(node, head_sha):
            return True
        if typename == "IssueComment":
            return True
    return False


def pr_timeline_evidence(repo: str, number: int) -> tuple[str, list[dict[str, Any]]]:
    owner, name = repo.split("/", 1)
    before: str | None = None
    head_sha: str | None = None
    timeline_nodes: list[dict[str, Any]] = []
    while True:
        fields: dict[str, object] = {"owner": owner, "name": name, "number": number}
        if before is not None:
            fields["before"] = before
        pr = graphql(PR_TIMELINE_QUERY, **fields).get("data", {}).get("repository", {}).get("pullRequest")
        if not isinstance(pr, dict):
            raise GhError(f"{repo}#{number}: GraphQL did not return a pull request")
        page_head_sha = pr.get("headRefOid")
        commit_nodes = pr.get("commits", {}).get("nodes", [])
        commit_sha = (commit_nodes[-1].get("commit", {}) if commit_nodes else {}).get("oid")
        if not isinstance(page_head_sha, str) or not page_head_sha:
            raise GhError(f"{repo}#{number}: GraphQL did not return headRefOid")
        if commit_sha != page_head_sha:
            raise GhError(f"{repo}#{number}: headRefOid {page_head_sha} disagrees with commits.last {commit_sha}")
        if head_sha is None:
            head_sha = page_head_sha
        elif head_sha != page_head_sha:
            raise GhError(f"{repo}#{number}: headRefOid changed while paging timeline")
        timeline = pr.get("timelineItems")
        if not isinstance(timeline, dict):
            raise GhError(f"{repo}#{number}: GraphQL did not return timeline items")
        nodes = timeline.get("nodes", [])
        if not isinstance(nodes, list):
            raise GhError(f"{repo}#{number}: GraphQL did not return timeline nodes")
        page_nodes = [node for node in nodes if isinstance(node, dict)]
        timeline_nodes = page_nodes + timeline_nodes
        if any(timeline_head_oid(node) == head_sha for node in page_nodes):
            break
        page_info = timeline.get("pageInfo")
        start_cursor = page_info.get("startCursor") if isinstance(page_info, dict) and page_info.get("hasPreviousPage") else None
        if not isinstance(start_cursor, str) or not start_cursor:
            break
        before = start_cursor
    if head_sha is None:
        raise GhError(f"{repo}#{number}: GraphQL did not return headRefOid")
    return head_sha, merge_review_comment_nodes(timeline_nodes, pull_review_comment_nodes(repo, number, head_sha=head_sha))


def check_run_recency_key(item: dict[str, Any]) -> tuple[str, str]:
    started = next((item.get(k) for k in ("started_at", "startedAt", "created_at", "createdAt", "completed_at", "completedAt") if item.get(k)), "")
    return str(started), str(item.get("completed_at") or item.get("completedAt") or "")


def github_actions_workflow_run_id(item: dict[str, Any]) -> str | None:
    details_url = item.get("details_url") or item.get("detailsUrl")
    match = re.search(r"/actions/runs/(\d+)(?:/|$)", details_url) if isinstance(details_url, str) else None
    return match.group(1) if match else None


def github_actions_workflow_id(item: dict[str, Any]) -> str | None:
    workflow_id = item.get("_github_actions_workflow_id")
    return str(workflow_id) if isinstance(workflow_id, (int, str)) else None


def github_actions_workflow_run_recency_key(item: dict[str, Any]) -> tuple[str, tuple[str, str], int]:
    run_id = github_actions_workflow_run_id(item)
    return str(item.get("_github_actions_run_created_at") or ""), check_run_recency_key(item), int(run_id) if run_id and run_id.isdigit() else 0


def authoritative_ci_workflow_id(check_runs: list[dict[str, Any]]) -> str | None:
    required_runs = [item for item in check_runs if item.get("name") == "CI Required"]
    return github_actions_workflow_id(max(required_runs, key=check_run_recency_key)) if required_runs else None


def authoritative_ci_workflow_run_id(check_runs: list[dict[str, Any]], *, workflow_id: str | None) -> str | None:
    if workflow_id is None:
        return None
    runs = [item for item in check_runs if github_actions_workflow_id(item) == workflow_id and github_actions_workflow_run_id(item) is not None]
    return github_actions_workflow_run_id(max(runs, key=github_actions_workflow_run_recency_key)) if runs else None


def classify_check_state(
    check_runs: list[dict[str, Any]], combined_status: dict[str, Any], *, required_check_names: frozenset[str] = frozenset()
) -> str:
    wf_id = authoritative_ci_workflow_id(check_runs)
    wf_run = authoritative_ci_workflow_run_id(check_runs, workflow_id=wf_id)
    if wf_run is not None and wf_id is not None:
        check_runs = [item for item in check_runs if github_actions_workflow_id(item) != wf_id or github_actions_workflow_run_id(item) in {None, wf_run}]
    named: dict[str, dict[str, Any]] = {}
    unnamed: list[dict[str, Any]] = []
    for item in check_runs:
        name = item.get("name")
        if isinstance(name, str):
            if name not in named or check_run_recency_key(item) >= check_run_recency_key(named[name]):
                named[name] = item
        else:
            unnamed.append(item)
    seen_names: set[str] = set()
    states: list[str] = []
    for item in [*named.values(), *unnamed]:
        if isinstance(item.get("name"), str):
            seen_names.add(item["name"])
        states.append(str(item.get("conclusion") or "").upper() or str(item.get("status") or "").upper() or "UNKNOWN")
    for item in (combined_status.get("statuses", []) if isinstance(combined_status, dict) else []):
        if isinstance(item, dict):
            states.append(str(item.get("state") or "").upper())
    if not states:
        return "none"
    if any(s in FAIL_CHECK_STATES for s in states):
        return "failure"
    if any(s in PENDING_CHECK_STATES for s in states):
        return "pending"
    if required_check_names and not required_check_names <= seen_names:
        return "pending"
    return "success" if all(s in SUCCESS_CHECK_STATES for s in states) else "unknown"


def annotate_github_actions_workflow_ids(repo: str, check_runs: list[dict[str, Any]]) -> list[dict[str, Any]]:
    meta_by_run: dict[str, tuple[str, str | None]] = {}
    for run_id in {github_actions_workflow_run_id(item) for item in check_runs} - {None}:
        assert run_id is not None
        try:
            wf_run = gh_api(f"/repos/{repo}/actions/runs/{run_id}")
        except GhError:
            continue
        wf_id = wf_run.get("workflow_id") if isinstance(wf_run, dict) else None
        if isinstance(wf_id, (int, str)):
            created = wf_run.get("created_at") or wf_run.get("run_started_at")
            meta_by_run[run_id] = (str(wf_id), created if isinstance(created, str) else None)
    annotated: list[dict[str, Any]] = []
    for item in check_runs:
        run_id = github_actions_workflow_run_id(item)
        meta = meta_by_run.get(run_id) if run_id is not None else None
        if meta is None:
            annotated.append(item)
        else:
            extra = {"_github_actions_workflow_id": meta[0]}
            if meta[1] is not None:
                extra["_github_actions_run_created_at"] = meta[1]
            annotated.append({**item, **extra})
    return annotated


def commit_checks_state(repo: str, head_sha: str) -> str:
    check_runs = annotate_github_actions_workflow_ids(repo, paged_api(f"/repos/{repo}/commits/{head_sha}/check-runs"))
    combined = gh_api(f"/repos/{repo}/commits/{head_sha}/status")
    return classify_check_state(check_runs, combined if isinstance(combined, dict) else {}, required_check_names=REQUIRED_CHECKS_BY_REPO.get(repo, frozenset()))


def pr_merge_state(repo: str, number: int) -> str:
    payload = run_gh(["pr", "view", str(number), "--repo", repo, "--json", "mergeStateStatus,mergeable"], timeout_seconds=30)
    if not isinstance(payload, dict):
        raise GhError(f"{repo}#{number}: expected pull request object")
    if str(payload.get("mergeable") or "").upper() == "CONFLICTING":
        return "CONFLICTING"
    return str(payload.get("mergeStateStatus") or "").upper() or "UNKNOWN"


def workflow_runs_requiring_approval(repo: str, head_sha: str) -> tuple[int, ...]:
    runs = paged_api(f"/repos/{repo}/actions/runs?event=pull_request&head_sha={head_sha}")
    return tuple(
        run["id"] for run in runs
        if isinstance(run.get("id"), int)
        and (str(run.get("status") or "").lower() == "action_required" or str(run.get("conclusion") or "").lower() == "action_required")
    )


def unresolved_codex_finding_thread_urls(repo: str, number: int, *, head_sha: str, allowed_authors: set[str]) -> tuple[str, ...]:
    urls: list[str] = []
    for comment in _iter_unresolved_thread_comments(repo, number):
        if _nested_str(comment, "author", "login") not in allowed_authors:
            continue
        body = comment.get("body")
        if not is_needs_work_codex_body(body):
            continue
        if body_mentions_head(body, head_sha) or _nested_str(comment, "commit", "oid") == head_sha or _nested_str(comment, "originalCommit", "oid") == head_sha:
            url = comment.get("url")
            urls.append(str(url) if isinstance(url, str) else "unresolved Codex review thread")
    return tuple(urls)


def is_github_app_write_denial(exc: BaseException) -> bool:
    text = str(exc)
    return "Resource not accessible by integration" in text and "HTTP 403" in text


def write_warning(action: str, exc: BaseException) -> str:
    return f"{action}: skipped because the GitHub token cannot write this resource ({exc})"


def is_missing_issue_label(exc: BaseException) -> bool:
    text = str(exc)
    return "HTTP 404" in text and "Label does not exist" in text


def gh_api_write(
    path: str, *, method: str = "GET", input_json: Any | None = None,
    tolerate_permission_errors: bool, tolerate_missing: bool = False, action: str,
) -> str | None:
    try:
        gh_api(path, method=method, input_json=input_json)
    except GhError as exc:
        if tolerate_missing and is_missing_issue_label(exc):
            return None
        if tolerate_permission_errors and is_github_app_write_denial(exc):
            return write_warning(action, exc)
        raise
    return None


def run_gh_write(args: list[str], *, timeout_seconds: int, tolerate_permission_errors: bool, action: str) -> str | None:
    try:
        run_gh(args, timeout_seconds=timeout_seconds)
    except GhError as exc:
        if tolerate_permission_errors and is_github_app_write_denial(exc):
            return write_warning(action, exc)
        raise
    return None


def ensure_label(repo: str, label: str, *, color: str, description: str, apply: bool, tolerate_permission_errors: bool = False) -> tuple[str, ...]:
    if not apply:
        return ()
    try:
        gh_api(f"/repos/{repo}/labels/{quote(label, safe='')}")
        return ()
    except GhError as exc:
        if "HTTP 404" not in str(exc):
            raise
    try:
        warning = gh_api_write(
            f"/repos/{repo}/labels", method="POST",
            input_json={"name": label, "color": color, "description": description},
            tolerate_permission_errors=tolerate_permission_errors, action=f"create label {repo}:{label}",
        )
        return (warning,) if warning else ()
    except GhError as exc:
        if "already_exists" not in str(exc) and "already exists" not in str(exc).lower():
            raise
    return ()


def _label_action(wants: bool, has: bool) -> str:
    return "add" if wants and not has else ("remove" if has and not wants else "keep")


def decide_pr(repo: str, number: int, *, allowed_authors: set[str], ignore_checks: bool) -> SyncDecision:
    head_sha, timeline_nodes = pr_timeline_evidence(repo, number)
    labels = issue_label_names(repo, number)
    checks_state = commit_checks_state(repo, head_sha)
    merge_state = pr_merge_state(repo, number)
    review_state, review_node = find_current_head_codex_review_state(timeline_nodes, head_sha=head_sha, allowed_authors=allowed_authors)
    unresolved_urls = unresolved_codex_finding_thread_urls(repo, number, head_sha=head_sha, allowed_authors=allowed_authors)
    has_codex_news = has_codex_news_after_current_head(timeline_nodes, head_sha=head_sha, allowed_authors=allowed_authors)
    has_ok_label, has_needs_work_label = CODEX_OK_LABEL in labels, CODEX_NEEDS_WORK_LABEL in labels
    legacy_labels = frozenset(label for label in labels if label in LEGACY_CODEX_LABELS)
    review_reasons = {
        "none": "no provable clean Codex review for current head",
        "pending": "Codex review request is acknowledged but still pending",
        "needs_work": "Codex raised current-head review issues",
    }
    reason_parts = [review_reasons.get(review_state, "clean Codex review matches current head")]
    wants_ok, wants_needs_work = review_state == "clean", review_state == "needs_work"
    if unresolved_urls and review_state != "clean":
        wants_ok, wants_needs_work = False, True
        reason_parts.append(f"unresolved Codex review threads: {len(unresolved_urls)}")
    if not ignore_checks and checks_state != "success":
        wants_ok = False
        reason_parts.append(f"checks are {checks_state}")
    if not ignore_checks and merge_state in UNMERGEABLE_STATES | {"CONFLICTING"}:
        wants_ok = False
        reason_parts.append(f"merge state is {merge_state.lower()}")
    if not ignore_checks and merge_state == "UNKNOWN" and not has_ok_label:
        wants_ok = False
        reason_parts.append("merge state is still unknown")
    mergeable_known = merge_state not in UNMERGEABLE_STATES | {"CONFLICTING", "UNKNOWN"}
    trigger = review_state == "none" and checks_state == "success" and mergeable_known and not has_codex_news
    if trigger:
        reason_parts.append("current-head CI is green and no Codex news exists after head")
    approve_ids = workflow_runs_requiring_approval(repo, head_sha) if review_state == "clean" and mergeable_known else ()
    if approve_ids:
        reason_parts.append("workflow runs need approval: " + ",".join(str(rid) for rid in approve_ids))
    review_url = unresolved_urls[0] if unresolved_urls else (node_url(review_node) if isinstance(review_node, dict) else None)
    return SyncDecision(
        repo=repo, number=number, head_sha=head_sha,
        has_ok_label=has_ok_label, wants_ok_label=wants_ok, ok_action=_label_action(wants_ok, has_ok_label),
        has_needs_work_label=has_needs_work_label, wants_needs_work_label=wants_needs_work,
        needs_work_action=_label_action(wants_needs_work, has_needs_work_label),
        legacy_labels=legacy_labels, reason="; ".join(reason_parts), review_url=review_url,
        review_state=review_state, checks_state=checks_state, merge_state=merge_state,
        trigger_codex_review=trigger, approve_workflow_run_ids=approve_ids,
    )


def apply_decision(decision: SyncDecision, *, tolerate_permission_errors: bool = False) -> tuple[str, ...]:
    warnings: list[str] = []
    base = f"/repos/{decision.repo}/issues/{decision.number}/labels"

    def record(warning: str | None) -> None:
        if warning:
            warnings.append(warning)

    for action, label in ((decision.ok_action, CODEX_OK_LABEL), (decision.needs_work_action, CODEX_NEEDS_WORK_LABEL)):
        if action == "add":
            record(gh_api_write(base, method="POST", input_json={"labels": [label]}, tolerate_permission_errors=tolerate_permission_errors, action=f"add {label} to {decision.repo}#{decision.number}"))
        elif action == "remove":
            record(gh_api_write(f"{base}/{quote(label, safe='')}", method="DELETE", tolerate_permission_errors=tolerate_permission_errors, tolerate_missing=True, action=f"remove {label} from {decision.repo}#{decision.number}"))
    for label in decision.legacy_labels:
        record(gh_api_write(f"{base}/{quote(label, safe='')}", method="DELETE", tolerate_permission_errors=tolerate_permission_errors, tolerate_missing=True, action=f"remove legacy {label} from {decision.repo}#{decision.number}"))
    return tuple(warnings)


def trigger_codex_review(decision: SyncDecision, *, body: str, tolerate_permission_errors: bool = False) -> tuple[str, ...]:
    warning = run_gh_write(
        ["api", "--method", "POST", f"/repos/{decision.repo}/issues/{decision.number}/comments", "-f", f"body={body}"],
        timeout_seconds=30, tolerate_permission_errors=tolerate_permission_errors,
        action=f"request Codex review on {decision.repo}#{decision.number}",
    )
    return (warning,) if warning else ()


def approve_workflow_runs(decision: SyncDecision, *, tolerate_permission_errors: bool = False) -> tuple[str, ...]:
    return tuple(
        w for run_id in decision.approve_workflow_run_ids
        if (w := gh_api_write(
            f"/repos/{decision.repo}/actions/runs/{run_id}/approve", method="POST",
            tolerate_permission_errors=tolerate_permission_errors,
            action=f"approve workflow run {run_id} for {decision.repo}#{decision.number}",
        ))
    )


def parse_args(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Idempotently sync GitHub Codex review labels based on current-head Codex review state.")
    parser.add_argument("--repo", action="append", required=True, help="GitHub repo as owner/name. May repeat.")
    parser.add_argument("--pr", action="append", type=int, help="PR number to sync. May repeat.")
    parser.add_argument("--all-open", action="store_true", help="Sync all open PRs in each --repo.")
    parser.add_argument("--apply", action="store_true", help="Actually write labels. Default is dry-run.")
    parser.add_argument("--no-trigger-missing-codex", action="store_true", help="Do not post @codex review when current-head CI is green and Codex has no current-head news.")
    parser.add_argument("--no-approve-workflow-runs", action="store_true", help="Do not approve action_required fork workflow runs after a current-head clean Codex review on a mergeable PR.")
    parser.add_argument("--codex-review-command", default="@codex review", help="Issue comment body used to request a missing Codex review.")
    parser.add_argument("--ignore-checks", action="store_true", help="Ignore current-head CI state when deciding the ok label. Normally do not use this.")
    parser.add_argument("--tolerate-write-permission-errors", action="store_true", help="Log and continue when GitHub returns Resource not accessible by integration for writes.")
    parser.add_argument("--tolerate-read-errors", action="store_true", help="Log and continue when a selected PR cannot be classified due to a GitHub read/API error.")
    parser.add_argument("--reviewer-login", action="append", default=[], help="Allowed Codex reviewer login. May repeat.")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv or sys.argv[1:])
    allowed_authors = CODEX_REVIEW_AUTHORS | set(args.reviewer_login)
    had_error = False
    for repo in (repo_path(r) for r in args.repo):
        setup_warnings = [
            *ensure_label(repo, CODEX_OK_LABEL, color="0e8a16", description="Current PR head has green CI and a clean Codex review", apply=args.apply, tolerate_permission_errors=args.tolerate_write_permission_errors),
            *ensure_label(repo, CODEX_NEEDS_WORK_LABEL, color="d93f0b", description="Codex raised issues on the current PR head that still need work", apply=args.apply, tolerate_permission_errors=args.tolerate_write_permission_errors),
        ]
        for warning in setup_warnings:
            print(f"warning: {warning}", file=sys.stderr, flush=True)
        numbers = list_open_pr_numbers(repo) if args.all_open else list(args.pr or [])
        if not numbers:
            if args.all_open:
                print(f"{repo}: no open PRs to sync", flush=True)
                continue
            print(f"{repo}: no PRs selected; pass --pr or --all-open", file=sys.stderr)
            had_error = True
            continue
        classified_count = 0
        for number in sorted(set(numbers)):
            try:
                decision = decide_pr(repo, number, allowed_authors=allowed_authors, ignore_checks=args.ignore_checks)
            except GhError as exc:
                if not args.tolerate_read_errors:
                    had_error = True
                print(f"{repo}#{number}: {exc}", file=sys.stderr, flush=True)
                continue
            except Exception as exc:  # noqa: BLE001
                had_error = True
                print(f"{repo}#{number}: {exc}", file=sys.stderr, flush=True)
                continue
            classified_count += 1
            try:
                write_warnings: list[str] = []
                if args.apply:
                    write_warnings.extend(apply_decision(decision, tolerate_permission_errors=args.tolerate_write_permission_errors))
                    if decision.approve_workflow_run_ids and not args.no_approve_workflow_runs:
                        write_warnings.extend(approve_workflow_runs(decision, tolerate_permission_errors=args.tolerate_write_permission_errors))
                    if decision.trigger_codex_review and not args.no_trigger_missing_codex:
                        write_warnings.extend(trigger_codex_review(decision, body=args.codex_review_command, tolerate_permission_errors=args.tolerate_write_permission_errors))
                mode = "apply" if args.apply else "dry-run"
                print(
                    f"{mode} {repo}#{number}: head={decision.head_sha[:12]} checks={decision.checks_state} "
                    f"merge={decision.merge_state} review={decision.review_state} "
                    f"ok={decision.has_ok_label}->{decision.wants_ok_label}/{decision.ok_action} "
                    f"needs_work={decision.has_needs_work_label}->{decision.wants_needs_work_label}/{decision.needs_work_action} "
                    f"legacy={','.join(sorted(decision.legacy_labels)) or '-'} "
                    f"approve_runs={','.join(str(rid) for rid in decision.approve_workflow_run_ids) or '-'} "
                    f"trigger_codex={decision.trigger_codex_review and not args.no_trigger_missing_codex} "
                    f"reason={decision.reason}",
                    flush=True,
                )
                if decision.review_url:
                    print(f"  review_url={decision.review_url}", flush=True)
                for warning in write_warnings:
                    print(f"  write_warning={warning}", flush=True)
            except Exception as exc:  # noqa: BLE001
                had_error = True
                print(f"{repo}#{number}: {exc}", file=sys.stderr, flush=True)
        if args.tolerate_read_errors and classified_count == 0:
            had_error = True
            print(f"{repo}: all selected PRs failed classification; refusing a false-green tolerant run", file=sys.stderr, flush=True)
    return 1 if had_error else 0


if __name__ == "__main__":
    raise SystemExit(main())
