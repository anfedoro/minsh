"""Inventory trusted MINSH packages offline. No binaries or images are started."""

import argparse
import base64
import hashlib
import json
import re
import subprocess
import tarfile
import tempfile
import zipfile
from email.parser import BytesHeaderParser
from pathlib import Path

from deploy.distribution import check_server
from deploy.package_server import digest
from deploy.verify import inspect_release

PDFIUM = "github.com/klippa-app/go-pdfium"
NOTICE = re.compile(
    r"(?:licen[cs]e|copying|notice|patents)(?:\.[^/]+)?$", re.IGNORECASE
)


def module_files(cache, dep, sums):
    name, version, checksum = dep["Path"], dep["Version"], dep["Sum"]
    if "Replace" in dep or f"{name} {version} {checksum}" not in sums:
        raise ValueError(f"Unverified module: {name}")
    prefix = f"{name}@{version}/"
    key = re.sub("[A-Z]", lambda m: "!" + m[0].lower(), f"{name}/@v/{version}.zip")
    notices = {}
    wasm = None
    with zipfile.ZipFile(cache / "cache/download" / key) as archive:
        # Go h1 covers file names and contents, independent of ZIP compression.
        total = hashlib.sha256()
        for path in sorted(archive.namelist()):
            if not path.startswith(prefix) or "\n" in path:
                raise ValueError("Invalid module ZIP entry")
            data = archive.read(path)
            total.update(f"{hashlib.sha256(data).hexdigest()}  {path}\n".encode())
            relative = path.removeprefix(prefix)
            if NOTICE.fullmatch(relative) and data.strip():
                notices[relative] = data.decode()
            if name == PDFIUM and relative == "internal/pdfium_wasm/pdfium.wasm":
                wasm = data
        if checksum != "h1:" + base64.b64encode(total.digest()).decode():
            raise ValueError(f"Module ZIP mismatch: {name}")
    if not any(n.lower().startswith(("licen", "copying")) for n in notices):
        raise ValueError(f"Review missing root license: {name}")
    return notices, wasm


def clients(release, meta):
    go = json.loads(
        subprocess.check_output(
            ["go", "env", "-json", "GOMODCACHE", "GOROOT", "GOVERSION"]
        )
    )
    with tarfile.open(release / meta["source"]) as src:
        sums = set(src.extractfile("client/go.sum").read().decode().splitlines())
    notices = {
        go["GOVERSION"]: {
            n: (Path(go["GOROOT"]) / n).read_text() for n in ("LICENSE", "PATENTS")
        }
    }
    modules = {}
    result = {}
    for platform in meta["platforms"]:
        binary = release / ("minsh-" + platform.replace("/", "-"))
        build = json.loads(
            subprocess.check_output(["go", "version", "-m", "-json", binary])
        )
        settings = {s["Key"]: s["Value"] for s in build["Settings"]}
        if (
            build["GoVersion"] != go["GOVERSION"]
            or build["Path"] != "minsh/client/cmd/minsh-client"
            or platform != settings["GOOS"] + "/" + settings["GOARCH"]
        ):
            raise ValueError("Use the matching Go toolchain and client target")
        deps = []
        wasm = None
        for dep in build["Deps"]:
            key = dep["Path"] + "@" + dep["Version"]
            if key not in modules:
                texts, embedded = module_files(Path(go["GOMODCACHE"]), dep, sums)
                notices[key] = texts
                modules[key] = (dep, embedded)
            original, embedded = modules[key]
            if dep != original:
                raise ValueError("Conflicting module metadata")
            if dep["Path"] == PDFIUM:
                wasm = embedded
            deps.append(key)
        if not wasm or wasm not in binary.read_bytes():
            raise ValueError("Cannot match embedded PDFium to cached module")
        result[platform] = {
            "sha256": digest(binary),
            "modules": sorted(deps),
            "pdfium_wasm_sha256": hashlib.sha256(wasm).hexdigest(),
        }
    return {
        "toolchain": go["GOVERSION"],
        "targets": result,
        "module_sums": {k: v[0]["Sum"] for k, v in modules.items()},
        "notice_files": {k: sorted(v) for k, v in notices.items()},
    }, notices


def python_packages(layer):
    files = {}
    for entry in layer:
        path = entry.name.removeprefix("./")
        if (
            not path.startswith("opt/minsh/.venv/")
            or ".dist-info/" not in path
            or not entry.isfile()
        ):
            continue
        package, name = path.split(".dist-info/", 1)
        if name == "METADATA" or name.startswith("licenses/") or NOTICE.fullmatch(name):
            files.setdefault(package, {})[name] = layer.extractfile(entry).read()
    packages = {}
    for fileset in files.values():
        headers = BytesHeaderParser().parsebytes(fileset.pop("METADATA"))
        name, version = headers["Name"], headers["Version"]
        if not name or not version or name in packages:
            raise ValueError("Unexpected Python package metadata")
        packages[name] = {
            "version": version,
            "notices": {
                k: hashlib.sha256(v).hexdigest()
                for k, v in fileset.items()
                if v.strip()
            },
        }
    return packages


def server_inventory(image):
    # MINSH copies the complete virtual environment in a single Docker layer.
    found = []
    with tarfile.open(image) as archive:
        (item,) = json.load(archive.extractfile("manifest.json"))
        config = archive.extractfile(item["Config"]).read()
        ids = json.loads(config)["rootfs"]["diff_ids"]
        for path, expected in zip(item["Layers"], ids, strict=True):
            with archive.extractfile(path) as raw:
                if (
                    "sha256:" + hashlib.file_digest(raw, "sha256").hexdigest()
                    != expected
                ):
                    raise ValueError(
                        "Expected uncompressed Docker save layers matching the image"
                    )
                raw.seek(0)
                with tarfile.open(fileobj=raw, mode="r:") as layer:
                    if packages := python_packages(layer):
                        found.append(packages)
    if len(found) != 1 or "minsh-server" not in found[0]:
        raise ValueError("Expected a single application package layer")
    return {
        "image_id": "sha256:" + hashlib.sha256(config).hexdigest(),
        "packages": found[0],
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("release", type=Path)
    parser.add_argument("--server", type=Path)
    parser.add_argument(
        "--client-notices",
        type=Path,
        help="New draft text file outside the release directory",
    )
    args = parser.parse_args()
    meta, wheel = inspect_release(args.release)
    data, notices = clients(args.release, meta)
    report = {
        "source_sha256": meta["source_sha256"],
        "wheel_sha256": digest(wheel),
        "client": data,
    }
    if args.server:
        with tempfile.TemporaryDirectory() as tmp:
            image = check_server(args.release, args.server, Path(tmp))
            report["server"] = server_inventory(image)
    if args.client_notices:
        if args.client_notices.resolve().is_relative_to(args.release.resolve()):
            parser.error("Keep review files outside the release")
        with args.client_notices.open("x", encoding="utf-8") as out:
            print(
                "Review draft: Go toolchain and module root notices only. Embedded PDFium and its dependencies require separate review.",
                file=out,
            )
            for key, texts in sorted(notices.items()):
                for name, text in sorted(texts.items()):
                    print(f"\n--- {key} / {name} ---\n\n{text}", file=out)
    print(json.dumps(report, indent=2, sort_keys=True))


if __name__ == "__main__":
    main()
