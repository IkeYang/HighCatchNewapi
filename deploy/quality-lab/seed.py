"""Seed an initialized, stopped local quality-lab SQLite, never a gateway.

Only imports offline lab controls / version records and model labels. Never
copy real tokens, production users, dispatch logs, snapshots or destinations.
"""
import argparse
import copy
import hashlib
import hmac
import json
import os
import pathlib
import re
import secrets
import sqlite3
import stat
import uuid


def check(condition, message):
    if not condition:
        raise ValueError(message)


def encode(value):
    return json.dumps(value, separators=(",", ":"), ensure_ascii=False)


def digest(value):
    return hashlib.sha256(value.encode()).hexdigest()


def seed(args):
    db, legacy = args.db, args.legacy
    check(db.name == "quality-lab.sqlite" and db.is_absolute() and not db.is_symlink()
          and db.is_file() and not stat.S_IMODE(db.stat().st_mode) & 0o077
          and db.stat().st_uid == os.geteuid() and db.stat().st_nlink == 1,
          "expected private local quality-lab.sqlite")
    tenant = os.environ.get("HC_V7_TENANT_SECRET", "")
    check(len(tenant) >= 32, "missing lab tenant secret")
    controls = json.loads((legacy / "lab-controls.json").read_text("utf-8-sig"))
    history = json.loads((legacy / "history.json").read_text("utf-8-sig"))
    replay = json.loads(args.replay.read_text("utf-8"))
    check(history["schema_version"] == 2 and replay["schema_version"] == 3
          and replay.get("monitor_cohort") is True, "wrong sources")
    groups = {"R": "rapid", "F": "flagship", "K": "official_k"}
    check(len(controls) == 3 and {r["scope"] for r in controls} == set(groups),
          "expected R, F, K controls")
    archive = {b["model"]: b["actual_model"] for b in history["bindings"]}
    check(archive and all(b["actual_model"] == archive[b["model"]] for b in history["bindings"]),
          "ambiguous archive model")
    real = {b["actual_model"] for b in replay["bindings"]}
    check(real and not real.intersection(archive), "ambiguous source")
    mapping = dict(archive, **{m: m for m in real})
    check(len(mapping) <= 64 and all(re.fullmatch(r"[A-Za-z0-9_.:/-]{1,128}", name)
          for name in [*mapping, *mapping.values()]), "invalid model label")
    names = ",".join(sorted(mapping))
    old = sqlite3.connect((legacy / "lab-scheduler.sqlite").resolve().as_uri() + "?mode=ro", uri=True)
    try:
        check(old.execute("pragma integrity_check").fetchone() == ("ok",), "corrupt archive")
        versions = old.execute("SELECT pool_id,model,version,reason,stamp,document FROM records "
                               "WHERE dataset='QA-v31' AND kind='short_version' ORDER BY id").fetchall()
    finally:
        old.close()
    fingerprint = digest(encode([controls, versions, names]))
    conn = sqlite3.connect(db.as_uri() + ("?mode=rw" if args.apply else "?mode=ro"), uri=True, timeout=2)
    try:
        conn.execute("begin immediate" if args.apply else "begin")
        check(conn.execute("pragma integrity_check").fetchone() == ("ok",), "corrupt database")
        marker = conn.execute("select value from options where key='QualityLabSeed'").fetchone()
        if marker:
            check(marker == (fingerprint,), "different seed, use a fresh lab")
            check(conn.execute("select count(*) from channels where status!=2").fetchone() == (0,)
                  and conn.execute("select count(*) from pool_controls").fetchone() == (3,),
                  "invalid existing lab")
            print("already seeded, unchanged")
            return
        check(conn.execute("select count(*) from setups").fetchone() == (1,)
              and conn.execute("select role from users").fetchall() == [(100,)],
              "requires a fresh lab setup")
        for table in ("tokens", "channels", "abilities", "pool_tokens", "pool_controls", "pool_credentials", "pool_records"):
            check(not conn.execute("select 1 from " + table + " limit 1").fetchone(), "non-empty lab")
        revision = str(uuid.uuid4())
        inserts = []
        for row in controls:
            pool, cfg = row["scope"], row["config"]
            group, binding = groups[pool], cfg["binding"]
            check(cfg["pool_id"] == pool and binding["generation"] == 1 and binding["hc_group"] == group
                  and row["version"] == cfg["version"] and set(cfg["models"]) == set(archive),
                  "mismatched QA binding")
            tok = binding["token_id"]
            uid = 110 + tok
            check(tok in (1, 2, 3), "unexpected token id")
            binding["station_id"] = "quality-lab"
            for name in real:
                mc = copy.deepcopy(cfg["models"][sorted(archive)[0]])
                mc["current"]["model"] = name
                mc.pop("short_quality", None)
                cfg["models"][name] = mc
            for mc in cfg["models"].values():
                current = mc["current"]
                check(mc["mode"] == "off" and mc["rollout_bp"] == 0 and current["strategy"] == "auto"
                      and not mc.get("draft") and len(current["members"]) == 1, "unsafe lab policy")
                member = current["members"][0]
                check(member["channel_id"] == 1 and member["source_id"] == "vendor.invalid", "unexpected destination")
                member["credential_revision"] = revision
            inserts.append(('INSERT INTO users(id,username,password,display_name,"group",aff_code) VALUES (?,?,?,?,?,?)',
                            (uid, "lab-" + pool, "!", "Lab " + pool, group, secrets.token_hex(3))))
            inserts.append(('INSERT INTO tokens(id,user_id,key,name,"group",unlimited_quota,model_limits_enabled,model_limits) '
                            'VALUES(?,?,?,?,?,1,1,?)', (tok, uid, secrets.token_hex(24), "lab-" + pool, group, names)))
            inserts.append(("INSERT INTO pool_tokens(token_id,pool_id,revoked) VALUES(?,?,0)", (tok, pool)))
            inserts.append(("INSERT INTO pool_controls(scope,version,document) VALUES(?,?,?)", (pool, cfg["version"], encode(cfg))))
        for pool, model, version, reason, stamp, raw in versions:
            record = json.loads(raw)
            check(pool in groups and (model == "*" or model in archive)
                  and record["generation"] == 1 and record["model"] == model and record["version"] == version
                  and reason in ("save", "rollback", "initial", "inherit"), "invalid QA version")
            key = digest(encode(["qa-version", pool, model, version]))
            inserts.append(("INSERT INTO pool_records(key_hash,event_hash,kind,pool_id,model,version,reason,stamp,document) "
                            "VALUES(?,?,'short_version',?,?,?,?,?,?)", (key, digest(key + raw), pool, model, version, reason, stamp, raw)))
        print("validated", len(groups), "pools,", len(archive), "archive models,", len(real), "monitor models,", len(versions), "QA versions")
        if not args.apply:
            return
        url, key = "http://vendor.invalid", secrets.token_hex(24)
        fp = digest(url + "\0" + key)
        marker = hmac.digest(tenant.encode(), encode(["credential", 1, fp]).encode(), "sha256").hex()
        conn.execute('INSERT INTO channels(id,type,key,status,name,base_url,models,"group",model_mapping,channel_info) '
                     "VALUES(1,1,?,2,'Offline QA',?,?,?,?,'{}')", (key, url, names, ",".join(groups.values()), encode(mapping)))
        conn.execute("INSERT INTO pool_credentials(channel_id,marker,revision) VALUES(1,?,?)", (marker, revision))
        for sql, values in inserts:
            conn.execute(sql, values)
        ratios = dict(default=1, rapid=1.08, flagship=1.5, official_k=2.18)
        conn.execute("INSERT OR REPLACE INTO options(key,value) VALUES('GroupRatio',?)", (encode(ratios),))
        conn.execute("INSERT INTO options(key,value) VALUES('QualityLabSeed',?)", (fingerprint,))
        check(conn.execute("pragma integrity_check").fetchone() == ("ok",)
              and not conn.execute("pragma foreign_key_check").fetchone(), "invalid lab")
        conn.commit()
        print("committed offline controls, no relay destinations enabled")
    finally:
        conn.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for flag in ("db", "legacy", "replay"):
        parser.add_argument("--" + flag, required=True, type=pathlib.Path)
    parser.add_argument("--apply", action="store_true", help="commit after preflight, default is read only")
    seed(parser.parse_args())
