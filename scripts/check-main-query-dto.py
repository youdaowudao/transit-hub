#!/usr/bin/env python3
"""Compare the pinned AI main-query DTO field contract to a local Sub2API tree."""

import argparse
import json
import pathlib
import re
import subprocess
import sys


SOURCES = {
    "handler/dto/types.go": ["User", "AdminUser", "APIKey", "Group", "AdminGroup", "Account", "UsageLog", "AdminUsageLog", "UserSubscription", "AdminUserSubscription"],
    "service/ops_models.go": ["OpsErrorLog", "OpsErrorLogDetail", "OpsAdminErrorLogDetail", "OpsSystemLog"],
    "service/ops_error_records.go": ["OpsErrorRecord"],
    "service/ops_upstream_context.go": ["OpsUpstreamErrorEvent"],
    "service/ops_async_task.go": ["OpsAsyncTask"],
    "service/video_relay_task.go": ["VideoRelayAdminRow"],
    "service/channel.go": ["ChannelModelPricing", "PricingInterval"],
    "handler/admin/channel_handler.go": ["channelResponse", "channelModelPricingResponse", "pricingIntervalResponse"],
    "pkg/requestobservation/observation.go": ["Input", "Snapshot", "MemoryFailure"],
    "handler/admin/account_handler.go": ["AccountWithConcurrency"],
}

CONTRACTS = {
    "user": ["User", "AdminUser"], "key": ["APIKey"],
    "group": ["Group", "AdminGroup"], "account": ["Account", "AccountWithConcurrency"],
    "usage": ["UsageLog", "AdminUsageLog"],
    "error": ["OpsErrorLog", "OpsErrorLogDetail", "OpsAdminErrorLogDetail"],
    "errorRecord": ["OpsErrorLog", "OpsErrorRecord"],
    "subscription": ["UserSubscription", "AdminUserSubscription"],
    "video": ["VideoRelayAdminRow"], "groupPricing": ["ChannelModelPricing"],
    "channelPricing": ["channelModelPricingResponse"], "channel": ["channelResponse"],
    "observation": ["Input", "Snapshot"], "memory": ["MemoryFailure"],
    "groupPricingInterval": ["PricingInterval"], "channelPricingInterval": ["pricingIntervalResponse"],
    "attempt": ["OpsUpstreamErrorEvent"], "asyncTask": ["OpsAsyncTask"], "systemLog": ["OpsSystemLog"],
}


def field_shape(go_type):
    go_type = go_type.strip().lstrip("*")
    if go_type.startswith("[]"):
        return "array"
    if go_type.startswith("map["):
        return "object"
    if go_type in {"int", "int8", "int16", "int32", "int64", "uint", "uint32", "uint64", "float32", "float64"}:
        return "number"
    if go_type == "bool":
        return "bool"
    if go_type in {"string", "time.Time"} or go_type.endswith("BillingMode"):
        return "string"
    return "object"


def read_contracts(source):
    types = {}
    for filename, names in SOURCES.items():
        code = (source / "backend/internal" / filename).read_text()
        for name in names:
            match = re.search(r"^type " + re.escape(name) + r" struct \{\n(.*?)^\}", code, re.M | re.S)
            if not match:
                raise ValueError("Missing DTO: " + name)
            fields = {}
            for line in match[1].splitlines():
                tag = re.match(r'\s*\w+\s+([^`]+?)\s*`json:"([^",]+)', line)
                if tag and tag[2] != "-":
                    fields[tag[2]] = field_shape(tag[1])
            types[name] = fields
    result = {}
    for name, embeds in CONTRACTS.items():
        fields = {}
        for struct in embeds:
            fields.update(types[struct])
        result[name] = fields
    return result


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("source", type=pathlib.Path, help="local Sub2API checkout")
    parser.add_argument("--write", action="store_true", help="update the fixture after classifying changed fields")
    args = parser.parse_args()
    fixture = pathlib.Path(__file__).resolve().parents[1] / "backend/internal/modules/ai_call/testdata/sub2api_main_dto_fields.json"
    actual = read_contracts(args.source)
    revision = subprocess.check_output(["git", "-C", str(args.source), "rev-parse", "--short", "HEAD"], text=True).strip()
    if args.write:
        fixture.write_text(json.dumps({"source_revision": revision, "contracts": actual}, indent=2, sort_keys=True) + "\n")
        return 0
    saved = json.loads(fixture.read_text())["contracts"]
    changes = False
    for dto, fields in sorted(actual.items()):
        old = saved.get(dto, {})
        for field in sorted(set(old) | set(fields)):
            if old.get(field) != fields.get(field):
                print(f"{dto}.{field}: {old.get(field, 'absent')} -> {fields.get(field, 'absent')}")
                changes = True
    if changes:
        return 1
    print(f"DTO field contract matches Sub2API {revision}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
