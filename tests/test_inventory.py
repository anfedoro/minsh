"""Verify the offline inventory against packaged clients and synthetic layer data."""

import base64
import hashlib
import io
import json
import os
import tarfile
import zipfile
from pathlib import Path

import pytest

from deploy.inventory import PDFIUM, clients, module_files, server_inventory
from deploy.verify import inspect_release


@pytest.mark.skipif(
    not os.getenv("MINSH_TEST_RELEASE"), reason="requires built clients"
)
def test_packaged_clients():
    release = Path(os.environ["MINSH_TEST_RELEASE"])
    meta, _ = inspect_release(release)
    report, notices = clients(release, meta)
    assert sorted(report["targets"]) == meta["platforms"]
    for data in report["targets"].values():
        assert any(key.startswith(PDFIUM + "@") for key in data["modules"])
        assert all(notices[key] for key in data["modules"])
        assert len(data["pdfium_wasm_sha256"]) == 64


def test_module_cache_must_match_binary_and_source(tmp_path):
    path = tmp_path / "cache/download/example.org/!test/@v/v1.0.0.zip"
    path.parent.mkdir(parents=True)
    name = "example.org/Test@v1.0.0/LICENSE"
    data = b"review fixture"
    line = f"{hashlib.sha256(data).hexdigest()}  {name}\n"
    checksum = "h1:" + base64.b64encode(hashlib.sha256(line.encode()).digest()).decode()
    dep = {"Path": "example.org/Test", "Version": "v1.0.0", "Sum": checksum}
    sums = {"example.org/Test v1.0.0 " + checksum}
    with zipfile.ZipFile(path, "w") as archive:
        archive.writestr(name, data)
    assert module_files(tmp_path, dep, sums) == ({"LICENSE": data.decode()}, None)
    with pytest.raises(ValueError, match="Unverified"):
        module_files(tmp_path, dep, set())
    with zipfile.ZipFile(path, "w") as archive:
        archive.writestr(name, b"changed")
    with pytest.raises(ValueError, match="ZIP mismatch"):
        module_files(tmp_path, dep, sums)


def tar_bytes(files):
    data = io.BytesIO()
    with tarfile.open(fileobj=data, mode="w") as archive:
        for path, content in files.items():
            member = tarfile.TarInfo(path)
            member.size = len(content)
            archive.addfile(member, io.BytesIO(content))
    return data.getvalue()


def test_server_reports_only_application_packages_and_checks_layers(tmp_path):
    prefix = "opt/minsh/.venv/lib/python3.14/site-packages/"
    layer = tar_bytes(
        {
            prefix + "main.dist-info/METADATA": b"Name: minsh-server\nVersion: 1\n",
            prefix + "other.dist-info/METADATA": b"Name: other\nVersion: 2\n",
            prefix + "other.dist-info/licenses/LICENSE": b"terms",
            "usr/lib/examples.dist-info/METADATA": b"Name: example\nVersion: 3\n",
        }
    )
    image = tmp_path / "image.tar"
    files = {
        "manifest.json": b'[{"Config": "config", "Layers": ["layer"]}]',
        "config": json.dumps(
            {"rootfs": {"diff_ids": ["sha256:" + hashlib.sha256(layer).hexdigest()]}}
        ).encode(),
        "layer": layer,
    }
    image.write_bytes(tar_bytes(files))
    packages = server_inventory(image)["packages"]
    assert set(packages) == {"minsh-server", "other"}
    assert not packages["minsh-server"]["notices"]
    assert packages["other"]["notices"] == {
        "licenses/LICENSE": hashlib.sha256(b"terms").hexdigest()
    }
    files["layer"] = layer.replace(b"terms", b"other")
    image.write_bytes(tar_bytes(files))
    with pytest.raises(ValueError, match="layers"):
        server_inventory(image)
