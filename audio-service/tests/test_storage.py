"""StorageService testleri. Ag erisimi yok: sahte S3 istemcisi enjekte edilir."""

import pytest

from services.storage import StorageService


class FakeS3:
    """boto3 s3 istemcisinin testte kullanilan uclari."""

    def __init__(self):
        self.uploads = []
        self.downloads = []
        self.deleted = []

    def upload_fileobj(self, data, bucket, key, ExtraArgs=None):
        self.uploads.append((bucket, key, ExtraArgs))

    def download_file(self, bucket, key, path):
        self.downloads.append((bucket, key, path))
        with open(path, "wb") as f:
            f.write(b"ses")

    def delete_object(self, Bucket, Key):
        self.deleted.append((Bucket, Key))


@pytest.fixture
def service():
    return StorageService(
        account_id="hesap",
        access_key_id="access-key",
        secret_access_key="gizli",
        bucket="makeasinger-private",
        s3_client=FakeS3(),
    )


@pytest.mark.parametrize(
    "key",
    ["exports/a.mp3", "exports/a.zip", "vocals/p/s/t.wav", "masters/p/m.wav", ""],
)
def test_bucket_for_exports_private(service, key):
    service.upload(key, b"veri", "audio/mpeg")

    assert [u[0] for u in service.s3_client.uploads] == ["makeasinger-private"]


def test_upload_returns_private_host_url_for_exports(service):
    url = service.upload("exports/a.mp3", b"veri", "audio/mpeg")

    assert url == "https://makeasinger-private.r2.cloudflarestorage.com/exports/a.mp3"
    assert "makesinger-cdn" not in url


def test_download_key_to_file_uses_s3(service, tmp_path):
    target = tmp_path / "in.wav"
    service.download_key_to_file("masters/p/m.wav", str(target))

    assert service.s3_client.downloads == [
        ("makeasinger-private", "masters/p/m.wav", str(target))
    ]
    assert target.read_bytes() == b"ses"


def test_delete_uses_correct_bucket(service):
    service.delete("stems/p/s.wav")
    assert service.s3_client.deleted == [("makeasinger-private", "stems/p/s.wav")]
