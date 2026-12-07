"""Storage service for R2/S3 operations."""

import io
from typing import BinaryIO

import boto3


class StorageService:
    """Handles file storage operations with Cloudflare R2."""

    def __init__(
        self,
        account_id: str,
        access_key_id: str,
        secret_access_key: str,
        bucket: str,
        s3_client=None,
    ):
        # Tek (private) bucket: exports/ dahil her anahtar burada durur.
        self.bucket = bucket

        if s3_client is not None:
            # Testler sahte istemci enjekte eder; ag erisimi olmaz.
            self.s3_client = s3_client
            return

        endpoint_url = f"https://{account_id}.r2.cloudflarestorage.com"

        self.s3_client = boto3.client(
            "s3",
            endpoint_url=endpoint_url,
            aws_access_key_id=access_key_id,
            aws_secret_access_key=secret_access_key,
            region_name="auto",
        )

    def download_key_to_file(self, key: str, path: str) -> None:
        """Nesneyi S3 API ile indirir.

        Servisler arasi aktarim presigned URL KULLANMAZ: private nesneler
        icin acik bir adres uretmek gereksiz risk, ayrica yavas.
        """
        self.s3_client.download_file(self.bucket, key, path)

    def upload(self, key: str, data: bytes | BinaryIO, content_type: str) -> str:
        """Upload data to R2 and return its URL."""
        if isinstance(data, bytes):
            data = io.BytesIO(data)

        self.s3_client.upload_fileobj(
            data,
            self.bucket,
            key,
            ExtraArgs={"ContentType": content_type},
        )

        return self.url_for(key)

    def upload_file(self, key: str, path: str, content_type: str) -> str:
        """Upload a file from local path to R2."""
        with open(path, "rb") as f:
            return self.upload(key, f, content_type)

    def url_for(self, key: str) -> str:
        """Anahtarin R2 adresi (private bucket).

        Istemciye giden presigned URL'yi core-service uretir (URLFor); burada
        uretilen adres yalnizca Go'ya donen output_url alanidir ve Go onu
        anahtara cevirip yeniden imzalar.
        """
        return f"https://{self.bucket}.r2.cloudflarestorage.com/{key}"

    def delete(self, key: str) -> None:
        """Delete a file from R2."""
        self.s3_client.delete_object(Bucket=self.bucket, Key=key)
