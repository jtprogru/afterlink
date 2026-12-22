import hashlib

import pytest

from afterlink.adapters.files import Files
from afterlink.ports import Artifact, Conflict, StorageError


def test_immutable_version(tmp_path):
    files = Files(tmp_path / "original")
    art = files.put(5, "v1", "html", b"abc")
    assert art == Artifact("5/v1.html", 3, hashlib.sha256(b"abc").hexdigest())
    assert files.inspect(art.key) == art
    with pytest.raises(Conflict):
        files.put(5, "v1", "html", b"def")
    files.put(5, "v2", "html", b"def")
    (tmp_path / "original").rename(root := tmp_path / "restored")
    assert Files(root).open(art.key) == b"abc"


def test_unsafe_keys_and_links(tmp_path):
    files = Files(tmp_path)
    secret = tmp_path / "other"
    secret.write_bytes(b"not an artifact")
    files.put(1, "v1", "md", b"ok")
    (tmp_path / "target/1/link.md").symlink_to(secret)
    (tmp_path / "target/2").symlink_to(tmp_path)
    for key in (str(secret), "../other", "1/link.md", "1/lost.md"):
        with pytest.raises(StorageError):
            files.open(key)
    for args in [(2, "escape", "html"), (1, "../../other", "md"), (1, "x", "php")]:
        with pytest.raises(StorageError):
            files.put(*args, b"other")
    assert not (tmp_path / "escape.html").exists()
