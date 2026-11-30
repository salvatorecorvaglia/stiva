package compatibility

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

func TestCompatibility(t *testing.T) {
	endpoint := os.Getenv("STIVA_TEST_ENDPOINT")
	if endpoint == "" {
		t.Skip("set STIVA_TEST_ENDPOINT to an isolated Stiva instance")
	}
	access, secret := os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY")
	if access == "" || secret == "" {
		t.Fatal("AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY are required")
	}
	region := os.Getenv("AWS_DEFAULT_REGION")
	if region == "" {
		region = "us-east-1"
	}
	client := s3.New(s3.Options{
		Region: region, BaseEndpoint: aws.String(endpoint), UsePathStyle: true,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: access, SecretAccessKey: secret}, nil
		}),
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	bucket := aws.String("stiva-sdk-" + strings.ToLower(rand.Text()))
	if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: bucket}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		versions, err := client.ListObjectVersions(cleanup, &s3.ListObjectVersionsInput{Bucket: bucket})
		if err != nil {
			t.Error(err)
			return
		}
		for _, v := range versions.Versions {
			_, _ = client.DeleteObject(cleanup, &s3.DeleteObjectInput{Bucket: bucket, Key: v.Key, VersionId: v.VersionId})
		}
		for _, v := range versions.DeleteMarkers {
			_, _ = client.DeleteObject(cleanup, &s3.DeleteObjectInput{Bucket: bucket, Key: v.Key, VersionId: v.VersionId})
		}
		if _, err := client.DeleteBucket(cleanup, &s3.DeleteBucketInput{Bucket: bucket}); err != nil {
			t.Error(err)
		}
	}()
	_, err := client.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
		Bucket: bucket, VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled},
	})
	if err != nil {
		t.Fatal(err)
	}
	key := aws.String("prefix/space + ü.txt")
	put := func(body string, condition *string) (*s3.PutObjectOutput, error) {
		return client.PutObject(ctx, &s3.PutObjectInput{
			Bucket: bucket, Key: key, Body: strings.NewReader(body), IfNoneMatch: condition,
			ChecksumAlgorithm: types.ChecksumAlgorithmSha256, Metadata: map[string]string{"client": "go-v2"},
		})
	}
	old, err := put("previous", aws.String("*"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = put("must not overwrite", aws.String("*"))
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "PreconditionFailed" {
		t.Fatalf("conditional write: %v", err)
	}
	if _, err := put("latest", nil); err != nil {
		t.Fatal(err)
	}
	got, err := client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: bucket, Key: key, VersionId: old.VersionId, ChecksumMode: types.ChecksumModeEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(got.Body)
	_ = got.Body.Close()
	if readErr != nil || string(body) != "previous" || got.Metadata["client"] != "go-v2" || aws.ToString(got.ChecksumSHA256) == "" {
		t.Fatalf("version read: %q, %v", body, readErr)
	}
	multipartKey := aws.String("prefix/multipart")
	upload, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: bucket, Key: multipartKey, ChecksumAlgorithm: types.ChecksumAlgorithmSha256,
		ChecksumType: types.ChecksumTypeComposite,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_, _ = client.AbortMultipartUpload(cleanup, &s3.AbortMultipartUploadInput{Bucket: bucket, Key: multipartKey, UploadId: upload.UploadId})
	}()
	part, err := client.UploadPart(ctx, &s3.UploadPartInput{
		Bucket: bucket, Key: multipartKey, UploadId: upload.UploadId, PartNumber: aws.Int32(1),
		Body: strings.NewReader("multipart contents"), ChecksumAlgorithm: types.ChecksumAlgorithmSha256,
	})
	if err != nil {
		t.Fatal(err)
	}
	completion, err := client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: bucket, Key: multipartKey, UploadId: upload.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{{
			PartNumber: aws.Int32(1), ETag: part.ETag, ChecksumSHA256: part.ChecksumSHA256,
		}}},
	})
	if err != nil || !strings.HasSuffix(aws.ToString(completion.ChecksumSHA256), "-1") {
		t.Fatalf("multipart complete: %+v, %v", completion, err)
	}
	first, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: bucket, Prefix: aws.String("prefix/"), MaxKeys: aws.Int32(1)})
	if err != nil || !aws.ToBool(first.IsTruncated) || aws.ToString(first.NextContinuationToken) == "" {
		t.Fatalf("first page: %+v, %v", first, err)
	}
	second, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: bucket, Prefix: aws.String("prefix/"), ContinuationToken: first.NextContinuationToken})
	if err != nil || len(second.Contents) != 1 || aws.ToString(second.Contents[0].Key) == aws.ToString(first.Contents[0].Key) {
		t.Fatalf("second page: %+v, %v", second, err)
	}
	presigned, err := s3.NewPresignClient(client).PresignGetObject(ctx, &s3.GetObjectInput{Bucket: bucket, Key: key})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, presigned.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, readErr = io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK || readErr != nil || string(body) != "latest" {
		t.Fatalf("presigned GET: %d, %q, %v", res.StatusCode, body, readErr)
	}
}
