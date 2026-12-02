"""StorageService testleri. Ag erisimi yok: sahte S3 istemcisi enjekte edilir."""

import pytest

from services.storage import StorageService, bucket_for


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
        public_bucket="makeasinger-public",
        private_bucket="makeasinger-private",
        public_url="https://makesinger-cdn.celalettindemir.dev",
        s3_client=FakeS3(),
    )


@pytest.mark.parametrize(
    "key,expected",
    [
        ("exports/a.mp3", "makeasinger-public"),
        ("exports/a.zip", "makeasinger-public"),
        ("vocals/p/s/t.wav", "makeasinger-private"),
        ("masters/p/m.wav", "makeasinger-private"),
        ("stems/p/s.wav", "makeasinger-private"),
        ("bilinmeyen/x.bin", "makeasinger-private"),
        ("", "makeasinger-private"),
        ("exportsa.mp3", "makeasinger-private"),
    ],
)
def test_bucket_for(key, expected):
    assert bucket_for(key, "makeasinger-public", "makeasinger-private") == expected


def test_upload_picks_correct_bucket(service):
    service.upload("exports/a.mp3", b"veri", "audio/mpeg")
    service.upload("vocals/p/s/t.wav", b"veri", "audio/wav")

    buckets = [y[0] for y in service.s3_client.uploads]
    assert buckets == ["makeasinger-public", "makeasinger-private"]


def test_url_for_public_cdn_url(service):
    assert (
        service.url_for("exports/a.mp3")
        == "https://makesinger-cdn.celalettindemir.dev/exports/a.mp3"
    )


def test_url_for_private_gives_no_cdn_url(service):
    url = service.url_for("vocals/p/s/t.wav")
    assert "makesinger-cdn" not in url
    assert "makeasinger-private" in url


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
