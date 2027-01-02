"""Sample a filtered JPEG, submit short-lived boxes and optionally trigger a graph."""

import asyncio
import re
import secrets
import sys
import time

from gateway import (GRAPH, MAX_EVENT, NAME, Gateway, cli, dump, endpoint, http_session,
                     now_ms, number, parse, require, response_body, secret, validate_gateway)


MAX_IMAGE = 8 << 20
TRACK_ID = re.compile(r"[A-Za-z0-9._-]{1,64}")


def validate(cfg):
    require(cfg.keys() <= {"gateway", "source", "sample_filter", "filter", "model", "width", "height",
                           "interval", "timeout", "score", "ttl_seconds", "graph", "preview_tracking"}, "unknown model option")
    validate_gateway(cfg)
    model = endpoint(cfg["model"], ("http", "https"))
    require(model.path.startswith("/") and cfg["model"].split("/", 3)[2] != cfg["gateway"].split("/")[2],
            "model endpoint must be separate and include a path")
    for key in ("source", "sample_filter", "filter"):
        require(NAME.fullmatch(cfg[key]), "invalid source or filter id")
    tracking = cfg.setdefault("preview_tracking", False)
    require(type(tracking) is bool, "invalid preview tracking option")
    if tracking:
        require(cfg["sample_filter"] == cfg["filter"] and "width" not in cfg and "height" not in cfg,
                "preview tracking uses the same filter and the sampled output dimensions")
    else:
        for key in ("width", "height"):
            require(type(cfg[key]) is int and 2 <= cfg[key] <= 8192, "invalid detection canvas")
    for key, default, lower, upper in (("interval", 5, 1, 3600), ("timeout", 3, 0.25, 15), ("score", 0.5, 0, 1)):
        require(number(cfg.setdefault(key, default)) and lower <= cfg[key] <= upper, "invalid model limit")
    require(type(cfg.setdefault("ttl_seconds", 15)) is int and 1 <= cfg["ttl_seconds"] <= 60,
            "invalid box TTL")
    if "graph" in cfg:
        require(GRAPH.fullmatch(cfg["graph"]), "invalid graph id")


def result(cfg, response):
    require(isinstance(response, dict) and response.keys() <= {"detections", "measurements"},
            "invalid model response")
    objects = response["detections"]
    require(isinstance(objects, list) and len(objects) <= 64, "invalid detection list")
    selected = []
    tracks = set()
    fields = {"x", "y", "width", "height", "score", "label"}
    for obj in objects:
        require(isinstance(obj, dict) and fields <= obj.keys() <= fields | {"track_id"},
                "invalid detection object")
        require(all(number(obj[k]) and 0 <= obj[k] <= 1 for k in ("x", "y", "width", "height", "score")) and
                obj["width"] > 0 and obj["height"] > 0 and
                obj["x"] + obj["width"] <= 1 and obj["y"] + obj["height"] <= 1 and isinstance(obj["label"], str) and
                re.fullmatch(r"[\w .-]{1,48}", obj["label"]), "invalid detection coordinates or label")
        if "track_id" in obj:
            track = obj["track_id"]
            require(isinstance(track, str) and TRACK_ID.fullmatch(track) and track not in (".", "..") and track not in tracks,
                    "invalid or repeated track ID")
            tracks.add(track)
        if obj["score"] >= cfg["score"]:
            selected.append(obj)
    selected.sort(key=lambda obj: obj["score"], reverse=True)
    boxes = []
    for obj in selected:
        x = round(obj["x"] * cfg["width"])
        y = round(obj["y"] * cfg["height"])
        width = round((obj["x"] + obj["width"]) * cfg["width"]) - x
        height = round((obj["y"] + obj["height"]) * cfg["height"]) - y
        if width >= 2 and height >= 2:
            box = {"x": x, "y": y, "width": width, "height": height}
            if cfg.get("preview_tracking") and "track_id" in obj:
                box["track_id"] = obj["track_id"]
            boxes.append(box)
        if len(boxes) == 8:
            break
    # Stable order lets the gateway renew unchanged geometry without an encoder restart.
    boxes.sort(key=lambda box: (box["x"], box["y"], box["width"], box["height"]))
    measurements = response.get("measurements", {})
    require(isinstance(measurements, dict) and len(measurements) <= 16 and
            all(GRAPH.fullmatch(k) and number(v) for k, v in measurements.items()), "invalid model measurements")
    return boxes, {"count": len(selected), "detections": selected[:8], "measurements": measurements}


async def sample(cfg, gateway, session, status=None):
    source = cfg["source"] + "/" + cfg["sample_filter"]
    started_ms = now_ms()
    params = {"source": source}
    tracking = cfg.get("preview_tracking", False)
    if tracking:
        params["detection_sample"] = "1"
    token = None
    async with gateway.request("/api/snapshot", params=params, timeout=10) as response:
        if tracking:
            token = response.headers.get("X-StreamBridge-Detection-Sample", "")
            require(re.fullmatch(r"[0-9a-f]{32}", token), "invalid detection sample token")
            bounds = {}
            for dimension in ("width", "height"):
                value = response.headers.get("X-StreamBridge-Detection-" + dimension.capitalize(), "")
                require(re.fullmatch(r"[0-9]{1,4}", value) and 2 <= int(value) <= 8192, "invalid detection sample dimensions")
                bounds[dimension] = int(value)
            cfg = cfg | bounds
        image = await response_body(response, MAX_IMAGE, "image/jpeg")
    require(image.startswith(b"\xff\xd8") and image.endswith(b"\xff\xd9"), "invalid snapshot")
    received_ms = now_ms()
    if status:
        status.count("received")
        status.phase("busy", "model")
    headers = {"Content-Type": "image/jpeg", "Authorization": "Bearer " + secret("STREAMBRIDGE_MODEL_TOKEN")}
    deadline = time.monotonic() + cfg["timeout"]
    async with session.post(cfg["model"], data=image, headers=headers,
                            allow_redirects=False, timeout=cfg["timeout"]) as response:
        require(response.status == 200, "model service unavailable")
        reply = parse(await response_body(response, MAX_EVENT, "application/json"))
    boxes, payload = result(cfg, reply)
    require(time.monotonic() < deadline, "model result expired")
    command = {"source": cfg["source"], "filter_id": cfg["filter"],
               "ttl_seconds": cfg["ttl_seconds"], "boxes": boxes}
    if token is not None:
        command["sample_token"] = token
    if status:
        status.phase("busy", "gateway")
    async with gateway.request("/api/detections", dump(command)) as response:
        applied = parse(await response_body(response, 4096, "application/json"))
        require(applied.get("ok") is True, "detection update failed")
    if "graph" in cfg:
        payload.update(source=cfg["source"], request_ms=started_ms, received_ms=received_ms)
        return await gateway.event(cfg, "detection-" + secrets.token_hex(16), payload)
    return "applied"


async def run(cfg, config, once, status=None):
    validate(cfg)
    secret("STREAMBRIDGE_MODEL_TOKEN")
    if status:
        status.start("detect", cfg["model"].split(":", 1)[0].lower(), "inference")
    async with http_session() as session:
        gateway = Gateway(cfg, session)
        failures = 0
        while True:
            try:
                if status:
                    status.begin("sample")
                outcome = await sample(cfg, gateway, session, status)
            except Exception as exc:
                if not failures:
                    print(f"抽帧、推理或投递失败 ({type(exc).__name__})", file=sys.stderr)
                failures = min(failures + 1, 5)
                if status:
                    status.failure(exc, 0 if once else max(cfg["interval"], 2 ** failures))
            else:
                if status:
                    status.finish(outcome)
                if failures:
                    print("推理链路恢复", file=sys.stderr)
                failures = 0
            if once:
                return int(failures > 0)
            await asyncio.sleep(max(cfg["interval"], 2 ** failures))


if __name__ == "__main__":
    cli(__doc__, run)
