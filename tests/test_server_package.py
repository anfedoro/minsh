"""Check release inputs and image identity without a Docker daemon."""

import hashlib
import io
import json
import os
import tarfile
from pathlib import Path

import pytest

from deploy.package_server import CONTEXT, image_id, prepare
from deploy.verify import inspect_release


@pytest.mark.parametrize("user", ["10001:10001", "", "root", "0:0", None])
def test_image_identity(tmp_path, user):
    tag = "minsh-server:example"
    labels = {"io.minsh.source.sha256": "source"}
    config = {"Labels": labels}
    if user is not None:
        config["User"] = user
    raw = json.dumps(
        {"architecture": "amd64", "os": "linux", "config": config}
    ).encode()
    manifest = json.dumps([{"RepoTags": [tag], "Config": "config.json"}]).encode()
    image = tmp_path / "image.tar"
    with tarfile.open(image, "w") as archive:
        for name, content in [("manifest.json", manifest), ("config.json", raw)]:
            entry = tarfile.TarInfo(name)
            entry.size = len(content)
            archive.addfile(entry, io.BytesIO(content))
    if user != "10001:10001":
        with pytest.raises(ValueError, match="image user"):
            image_id(image, tag, labels)
        return
    assert image_id(image, tag, labels) == "sha256:" + hashlib.sha256(raw).hexdigest()
    with pytest.raises(ValueError, match="manifest"):
        image_id(image, "minsh-server:other", labels)
    with pytest.raises(ValueError, match="metadata"):
        image_id(image, tag, {"io.minsh.source.sha256": "other"})


@pytest.mark.skipif(
    not os.environ.get("MINSH_TEST_RELEASE"), reason="requires packaged release"
)
def test_server_build_context(tmp_path):
    package = Path(os.environ["MINSH_TEST_RELEASE"])
    meta, wheel = inspect_release(package)
    tag, version, digest, templates = prepare(package, tmp_path)
    assert tag.endswith(meta["source_sha256"][:16])
    assert meta == version
    assert {
        p.relative_to(tmp_path).as_posix() for p in tmp_path.rglob("*") if p.is_file()
    } == {*CONTEXT, wheel.name}
    assert hashlib.sha256(wheel.read_bytes()).hexdigest() == digest
    assert (tmp_path / wheel.name).read_bytes() == wheel.read_bytes()
    for name in ("LICENSE", "NOTICE"):
        assert templates[name] == (tmp_path / name).read_text()
    compose = templates["compose.yaml"]
    assert 'user: "10001:10001"' in compose
    assert "build:" not in compose and "pull_policy: never" in compose
    assert "MINSH_BIND_ADDRESS:-127.0.0.1" in compose
    assert "network_mode: none" in compose and "driver: none" in compose
    assert "@IMAGE_ID@" in templates["load-server.sh"]
