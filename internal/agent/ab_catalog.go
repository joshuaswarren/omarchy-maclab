package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/omacom/omarchy-maclab/internal/api"
)

const (
	// DefaultImageCacheDir stores verified Omarchy OS image zips on Slot A.
	DefaultImageCacheDir = "/var/cache/maclab-images"
	// DefaultImageCacheMaxZips is the LRU cap on cached OS image zips.
	DefaultImageCacheMaxZips = 2

	// OmarchyInstallerTrustRootHex is Release/trust-root.ed25519.pub from
	// omacom/omarchy-mac-installer (32-byte raw Ed25519 public key).
	OmarchyInstallerTrustRootHex = "76c8c7f6de3d64d4e556bc0cb0979c5a73ef58d7b9c53244b4942d9f22009ec3"

	maxCatalogEnvelopeBytes = 2 << 20
	maxInstallerDataBytes   = 1 << 20
	maxImageZipBytes        = 16 << 30 // 16 GiB hard cap on downloaded OS image zips
)

// DefaultCatalogURLs returns the signed catalog URLs to try for a channel.
func DefaultCatalogURLs(channel string) []string {
	return []string{
		fmt.Sprintf("https://github.com/omacom/omarchy-mac-installer/releases/download/catalog-%s/catalog-%s.signed.json", channel, channel),
		fmt.Sprintf("https://mac.omarchy.org/v1/catalog-%s.signed.json", channel),
	}
}

type signedCatalogEnvelope struct {
	SchemaVersion int    `json:"schema_version"`
	Catalog       string `json:"catalog"`
	Signature     string `json:"signature"`
}

// SignedCatalog is the verified JSON inside catalog-<channel>.signed.json.
type SignedCatalog struct {
	SchemaVersion int            `json:"schemaVersion"`
	Channel       string         `json:"channel"`
	Sequence      int64          `json:"sequence"`
	IssuedAt      string         `json:"issuedAt"`
	Models        []CatalogModel `json:"models"`
}

// CatalogModel is one Mac entry in SignedCatalog.
type CatalogModel struct {
	DeviceIdentifier string          `json:"deviceIdentifier"`
	Status           string          `json:"status"`
	MetadataDigest   string          `json:"metadataDigest"`
	PayloadDigest    string          `json:"payloadDigest"`
	EvidenceRevision string          `json:"evidenceRevision"`
	MetadataArtifact CatalogArtifact `json:"metadataArtifact"`
	PayloadArtifact  CatalogArtifact `json:"payloadArtifact"`
}

// CatalogArtifact describes a downloadable file in SignedCatalog.
type CatalogArtifact struct {
	SourceURL string `json:"sourceURL"`
	FileName  string `json:"fileName"`
	SizeBytes int64  `json:"sizeBytes"`
}

// VerifyCatalogEnvelope checks the Ed25519 signature of catalog-<channel>.signed.json
// against pubKey (defaulting to OmarchyInstallerTrustRootHex when nil) and
// decodes the schemaVersion 4 catalog.
func VerifyCatalogEnvelope(data []byte, pubKey ed25519.PublicKey) (*SignedCatalog, error) {
	if len(pubKey) == 0 {
		raw, err := hex.DecodeString(OmarchyInstallerTrustRootHex)
		if err != nil {
			return nil, err
		}
		pubKey = ed25519.PublicKey(raw)
	}
	if len(pubKey) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("invalid catalog Ed25519 public key length %d", len(pubKey))
	}
	var env signedCatalogEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("parse catalog envelope: %w", err)
	}
	if env.SchemaVersion != 1 {
		return nil, fmt.Errorf("unsupported catalog envelope schema_version %d", env.SchemaVersion)
	}
	rawCatalog, err := base64.StdEncoding.DecodeString(env.Catalog)
	if err != nil || len(rawCatalog) == 0 {
		return nil, errors.New("catalog envelope has invalid base64 catalog")
	}
	rawSig, err := base64.StdEncoding.DecodeString(env.Signature)
	if err != nil || len(rawSig) != ed25519.SignatureSize {
		return nil, errors.New("catalog envelope has invalid base64 signature")
	}
	if !ed25519.Verify(pubKey, rawCatalog, rawSig) {
		return nil, errors.New("catalog Ed25519 signature verification failed")
	}
	var cat SignedCatalog
	if err := json.Unmarshal(rawCatalog, &cat); err != nil {
		return nil, fmt.Errorf("parse signed catalog: %w", err)
	}
	if cat.SchemaVersion != 4 {
		return nil, fmt.Errorf("unsupported signed catalog schemaVersion %d (want 4)", cat.SchemaVersion)
	}
	if cat.Sequence <= 0 {
		return nil, fmt.Errorf("signed catalog has non-positive sequence %d", cat.Sequence)
	}
	return &cat, nil
}

// SelectCatalogModel picks the enabled catalog entry matching deviceID (e.g.
// "apple,j815"). It never silently substitutes another model's entry.
// When allowUnlisted is true and deviceID is not listed, it falls back to an
// enabled entry ONLY when every enabled entry in the catalog shares the exact
// same non-empty PayloadDigest AND the exact same MetadataDigest (refusing
// unpinned metadataArtifact URLs without a digest), returning fallback=true
// and the entry used.
func SelectCatalogModel(cat *SignedCatalog, deviceID string, allowUnlisted bool) (model *CatalogModel, fallback bool, err error) {
	want := strings.ToLower(strings.TrimSpace(deviceID))
	var enabled []*CatalogModel
	for i := range cat.Models {
		m := &cat.Models[i]
		if !strings.EqualFold(m.Status, "enabled") {
			continue
		}
		if strings.EqualFold(m.DeviceIdentifier, want) {
			return m, false, nil
		}
		enabled = append(enabled, m)
	}
	if !allowUnlisted {
		return nil, false, fmt.Errorf("device %q is not enabled in %s catalog (pass --allow-unlisted-model when all enabled catalog entries share one payload and metadata digest, or pass --image-url + --sha256 / --image-file explicitly)", deviceID, cat.Channel)
	}
	if len(enabled) == 0 {
		return nil, false, fmt.Errorf("device %q is not enabled in %s catalog and catalog has no enabled models", deviceID, cat.Channel)
	}
	firstDigest := trimSHA256Prefix(enabled[0].PayloadDigest)
	if !reSHA256.MatchString(firstDigest) {
		return nil, false, fmt.Errorf("catalog entry %q has invalid payloadDigest %q", enabled[0].DeviceIdentifier, enabled[0].PayloadDigest)
	}
	firstMeta := trimSHA256Prefix(enabled[0].MetadataDigest)
	if firstMeta != "" && !reSHA256.MatchString(firstMeta) {
		return nil, false, fmt.Errorf("catalog entry %q has invalid metadataDigest %q", enabled[0].DeviceIdentifier, enabled[0].MetadataDigest)
	}
	if firstMeta == "" && enabled[0].MetadataArtifact.SourceURL != "" {
		return nil, false, fmt.Errorf("device %q is not enabled in %s catalog and --allow-unlisted-model refused: catalog entry %s has metadataArtifact without a uniform metadataDigest",
			deviceID, cat.Channel, enabled[0].DeviceIdentifier)
	}
	for _, m := range enabled[1:] {
		d := trimSHA256Prefix(m.PayloadDigest)
		if d != firstDigest {
			return nil, false, fmt.Errorf("device %q is not enabled in %s catalog and --allow-unlisted-model refused: enabled catalog entries do not share one payloadDigest (%s=%s, %s=%s)",
				deviceID, cat.Channel, enabled[0].DeviceIdentifier, firstDigest, m.DeviceIdentifier, d)
		}
		md := trimSHA256Prefix(m.MetadataDigest)
		if md != firstMeta {
			return nil, false, fmt.Errorf("device %q is not enabled in %s catalog and --allow-unlisted-model refused: enabled catalog entries do not share one metadataDigest (%s=%s, %s=%s)",
				deviceID, cat.Channel, enabled[0].DeviceIdentifier, firstMeta, m.DeviceIdentifier, md)
		}
		if firstMeta == "" && m.MetadataArtifact.SourceURL != "" {
			return nil, false, fmt.Errorf("device %q is not enabled in %s catalog and --allow-unlisted-model refused: catalog entry %s has metadataArtifact without a uniform metadataDigest",
				deviceID, cat.Channel, m.DeviceIdentifier)
		}
	}
	return enabled[0], true, nil
}

type installerDataDoc struct {
	OSList []struct {
		OmarchyTarget string   `json:"omarchy_target"`
		SupportedFW   []string `json:"supported_fw"`
	} `json:"os_list"`
}

// ParseInstallerDataSupportedFW extracts supported_fw from installer_data.json.
func ParseInstallerDataSupportedFW(data []byte) ([]string, error) {
	var doc installerDataDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse installer_data.json: %w", err)
	}
	if len(doc.OSList) == 0 {
		return nil, errors.New("installer_data.json has empty os_list")
	}
	for _, osEntry := range doc.OSList {
		if osEntry.OmarchyTarget == "apple-silicon-full-os" {
			return osEntry.SupportedFW, nil
		}
	}
	return doc.OSList[0].SupportedFW, nil
}

// ResolvedImage is a locally available, SHA-256 verified OS image zip.
type ResolvedImage struct {
	ZipPath          string
	SHA256           string
	Lane             string
	EvidenceRevision string
	CatalogModel     string
	CatalogFallback  bool
	SupportedFW      []string
}

// ImageCache manages verified OS image zip downloads on Slot A.
type ImageCache struct {
	Dir           string
	MaxZips       int
	MaxZipBytes   int64 // defaults to maxImageZipBytes (16 GiB)
	Client        *http.Client
	CatalogPubKey ed25519.PublicKey
	Log           func(string, ...any)
}

func (c *ImageCache) client() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return &http.Client{Timeout: 30 * time.Minute}
}

func (c *ImageCache) dir() string {
	if c.Dir != "" {
		return c.Dir
	}
	return DefaultImageCacheDir
}

func (c *ImageCache) maxZips() int {
	if c.MaxZips > 0 {
		return c.MaxZips
	}
	return DefaultImageCacheMaxZips
}

func (c *ImageCache) maxZipBytes() int64 {
	if c.MaxZipBytes > 0 {
		return c.MaxZipBytes
	}
	return maxImageZipBytes
}

func (c *ImageCache) logf(format string, args ...any) {
	if c.Log != nil {
		c.Log(format, args...)
	}
}

func trimSHA256Prefix(digest string) string {
	d := strings.ToLower(strings.TrimSpace(digest))
	return strings.TrimPrefix(d, "sha256:")
}

// Resolve ensures the requested ImageSource is present on disk and SHA-256 verified.
func (c *ImageCache) Resolve(ctx context.Context, src api.ImageSource, deviceID string, allowUnlisted bool, fetch Fetcher) (*ResolvedImage, error) {
	if err := src.Validate(true); err != nil {
		return nil, err
	}
	lane := src.EffectiveLane()

	if src.LocalPath != "" {
		st, err := os.Stat(src.LocalPath)
		if err != nil {
			return nil, fmt.Errorf("local image %s: %w", src.LocalPath, err)
		}
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("local image %s is not a regular file", src.LocalPath)
		}
		got, err := fileSHA256(src.LocalPath)
		if err != nil {
			return nil, fmt.Errorf("hash %s: %w", src.LocalPath, err)
		}
		want := trimSHA256Prefix(src.SHA256)
		if want != "" && got != want {
			return nil, fmt.Errorf("local image %s sha256 is %s, want %s", src.LocalPath, got, want)
		}
		var supportedFW []string
		if src.MetadataURL != "" {
			fw, err := c.fetchSupportedFW(ctx, src.MetadataURL, trimSHA256Prefix(src.MetadataSHA256))
			if err != nil {
				return nil, fmt.Errorf("fetch installer_data.json: %w", err)
			}
			supportedFW = fw
		}
		return &ResolvedImage{
			ZipPath:     src.LocalPath,
			SHA256:      got,
			Lane:        lane,
			SupportedFW: supportedFW,
		}, nil
	}

	if src.Artifact != "" {
		if fetch == nil {
			return nil, errors.New("artifact source requires a labd Fetcher")
		}
		sha := trimSHA256Prefix(src.Artifact)
		dst, err := c.ensureCachedArtifact(ctx, sha, fetch)
		if err != nil {
			return nil, err
		}
		var supportedFW []string
		if src.MetadataURL != "" {
			fw, err := c.fetchSupportedFW(ctx, src.MetadataURL, trimSHA256Prefix(src.MetadataSHA256))
			if err != nil {
				return nil, fmt.Errorf("fetch installer_data.json: %w", err)
			}
			supportedFW = fw
		}
		return &ResolvedImage{
			ZipPath:     dst,
			SHA256:      sha,
			Lane:        lane,
			SupportedFW: supportedFW,
		}, nil
	}

	var payloadURL, payloadSHA, metaURL, metaSHA, evidenceRev, catalogModel string
	var catalogFallback bool

	if src.Channel != "" {
		urls := DefaultCatalogURLs(src.Channel)
		if src.CatalogURL != "" {
			urls = []string{src.CatalogURL}
		}
		cat, err := c.fetchSignedCatalog(ctx, urls, src.Channel)
		if err != nil {
			return nil, err
		}
		model, fallback, err := SelectCatalogModel(cat, deviceID, allowUnlisted)
		if err != nil {
			return nil, err
		}
		catalogModel = model.DeviceIdentifier
		catalogFallback = fallback
		payloadURL = model.PayloadArtifact.SourceURL
		payloadSHA = trimSHA256Prefix(model.PayloadDigest)
		metaSHA = trimSHA256Prefix(model.MetadataDigest)
		// On unlisted-model fallback, only consume metadata/supported_fw when
		// metadataDigest is present (and verified uniform by SelectCatalogModel).
		if !fallback || reSHA256.MatchString(metaSHA) {
			metaURL = model.MetadataArtifact.SourceURL
		}
		evidenceRev = model.EvidenceRevision
		if payloadURL == "" || !reSHA256.MatchString(payloadSHA) {
			return nil, fmt.Errorf("catalog entry for %s has invalid payload artifact or digest", model.DeviceIdentifier)
		}
	} else {
		payloadURL = src.URL
		payloadSHA = trimSHA256Prefix(src.SHA256)
		metaURL = src.MetadataURL
		metaSHA = trimSHA256Prefix(src.MetadataSHA256)
	}

	var supportedFW []string
	if metaURL != "" {
		fw, err := c.fetchSupportedFW(ctx, metaURL, metaSHA)
		if err != nil {
			return nil, fmt.Errorf("fetch installer_data.json: %w", err)
		}
		supportedFW = fw
	}

	zipPath, err := c.DownloadResumable(ctx, payloadURL, payloadSHA)
	if err != nil {
		return nil, err
	}
	return &ResolvedImage{
		ZipPath:          zipPath,
		SHA256:           payloadSHA,
		Lane:             lane,
		EvidenceRevision: evidenceRev,
		CatalogModel:     catalogModel,
		CatalogFallback:  catalogFallback,
		SupportedFW:      supportedFW,
	}, nil
}

func (c *ImageCache) fetchSignedCatalog(ctx context.Context, urls []string, wantChannel string) (*SignedCatalog, error) {
	var errs []string
	for _, u := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", u, err))
			continue
		}
		resp, err := c.client().Do(req)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", u, err))
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, maxCatalogEnvelopeBytes+1))
		resp.Body.Close()
		if rerr != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", u, rerr))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			errs = append(errs, fmt.Sprintf("%s: HTTP %d", u, resp.StatusCode))
			continue
		}
		if len(body) > maxCatalogEnvelopeBytes {
			errs = append(errs, fmt.Sprintf("%s: catalog envelope too large", u))
			continue
		}
		cat, verr := VerifyCatalogEnvelope(body, c.CatalogPubKey)
		if verr != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", u, verr))
			continue
		}
		if wantChannel != "" && cat.Channel != wantChannel {
			errs = append(errs, fmt.Sprintf("%s: catalog channel %q, want %q", u, cat.Channel, wantChannel))
			continue
		}
		return cat, nil
	}
	return nil, fmt.Errorf("fetch signed %s catalog: %s", wantChannel, strings.Join(errs, "; "))
}

func (c *ImageCache) fetchSupportedFW(ctx context.Context, metaURL, wantSHA string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metaURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, metaURL)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxInstallerDataBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxInstallerDataBytes {
		return nil, errors.New("installer_data.json exceeds 1 MiB limit")
	}
	if wantSHA != "" {
		sum := sha256.Sum256(body)
		got := hex.EncodeToString(sum[:])
		if got != wantSHA {
			return nil, fmt.Errorf("installer_data.json sha256 %s, want %s", got, wantSHA)
		}
	}
	return ParseInstallerDataSupportedFW(body)
}

func (c *ImageCache) ensureCachedArtifact(ctx context.Context, sha string, fetch Fetcher) (string, error) {
	dir := c.dir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, sha+".zip")
	if c.verifyCached(dst, sha) {
		c.touch(dst)
		return dst, nil
	}
	tmp := dst + ".part"
	cleanupParts := func() {
		_ = os.Remove(tmp)
		// Agent.fetch writes its in-progress download to dst+".part" (i.e. <sha>.zip.part.part).
		_ = os.Remove(tmp + ".part")
	}
	cleanupParts()
	if err := fetch(ctx, sha, tmp); err != nil {
		cleanupParts()
		return "", fmt.Errorf("fetch artifact %s from labd: %w", sha, err)
	}
	got, err := fileSHA256(tmp)
	if err != nil {
		cleanupParts()
		return "", err
	}
	if got != sha {
		cleanupParts()
		return "", fmt.Errorf("artifact sha256 %s, want %s", got, sha)
	}
	if err := os.Rename(tmp, dst); err != nil {
		cleanupParts()
		return "", err
	}
	_ = os.Remove(tmp + ".part")
	c.prune(dst)
	return dst, nil
}

// DownloadResumable downloads url into the cache dir under <wantSHA>.zip,
// resuming an existing .part file via HTTP Range when supported, verifying
// SHA-256 before moving into place, and pruning older cached zips.
func (c *ImageCache) DownloadResumable(ctx context.Context, url, wantSHA string) (string, error) {
	wantSHA = trimSHA256Prefix(wantSHA)
	if !reSHA256.MatchString(wantSHA) {
		return "", fmt.Errorf("invalid expected sha256 %q", wantSHA)
	}
	dir := c.dir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, wantSHA+".zip")
	if c.verifyCached(dst, wantSHA) {
		c.logf("using cached verified image %s", dst)
		c.touch(dst)
		return dst, nil
	}
	part := dst + ".part"
	maxBytes := c.maxZipBytes()
	var offset int64
	if st, err := os.Stat(part); err == nil && st.Mode().IsRegular() {
		offset = st.Size()
		if offset > maxBytes {
			os.Remove(part)
			offset = 0
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()

	var f *os.File
	switch {
	case resp.StatusCode == http.StatusPartialContent && offset > 0:
		if resp.ContentLength > 0 && offset+resp.ContentLength > maxBytes {
			return "", fmt.Errorf("download %s: size %d exceeds %d byte limit", url, offset+resp.ContentLength, maxBytes)
		}
		c.logf("resuming image download at %d bytes", offset)
		f, err = os.OpenFile(part, os.O_WRONLY|os.O_APPEND, 0o644)
	case resp.StatusCode == http.StatusOK:
		if resp.ContentLength > maxBytes {
			return "", fmt.Errorf("download %s: size %d exceeds %d byte limit", url, resp.ContentLength, maxBytes)
		}
		offset = 0
		f, err = os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && offset > 0:
		// Might already be complete on disk; verify SHA-256 below.
		f = nil
	default:
		return "", fmt.Errorf("download %s: HTTP %d", url, resp.StatusCode)
	}
	if err != nil {
		return "", err
	}
	if f != nil {
		remaining := maxBytes - offset
		n, cerr := io.Copy(f, io.LimitReader(resp.Body, remaining+1))
		serr := f.Sync()
		clerr := f.Close()
		if cerr != nil {
			return "", fmt.Errorf("download %s: %w", url, cerr)
		}
		if serr != nil {
			return "", serr
		}
		if clerr != nil {
			return "", clerr
		}
		if n > remaining {
			os.Remove(part)
			return "", fmt.Errorf("download %s: exceeded %d byte limit", url, maxBytes)
		}
	}

	got, err := fileSHA256(part)
	if err != nil {
		return "", err
	}
	if got != wantSHA {
		os.Remove(part)
		return "", fmt.Errorf("downloaded %s sha256 %s, want %s", url, got, wantSHA)
	}
	if err := os.Rename(part, dst); err != nil {
		return "", err
	}
	c.touch(dst)
	c.prune(dst)
	return dst, nil
}

func (c *ImageCache) verifyCached(path, wantSHA string) bool {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	got, err := fileSHA256(path)
	return err == nil && got == wantSHA
}

func (c *ImageCache) touch(path string) {
	now := time.Now()
	_ = os.Chtimes(path, now, now)
}

func (c *ImageCache) prune(keep string) {
	ents, err := os.ReadDir(c.dir())
	if err != nil {
		return
	}
	type item struct {
		path  string
		mtime time.Time
	}
	var zips []item
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		p := filepath.Join(c.dir(), e.Name())
		// Remove stale partial downloads (.part / .part.part) left behind by
		// canceled or failed downloads once a completed image is committed.
		if strings.HasSuffix(e.Name(), ".part") {
			_ = os.Remove(p)
			continue
		}
		if !strings.HasSuffix(e.Name(), ".zip") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		zips = append(zips, item{path: p, mtime: info.ModTime()})
	}
	if len(zips) <= c.maxZips() {
		return
	}
	sort.Slice(zips, func(i, j int) bool {
		return zips[i].mtime.After(zips[j].mtime)
	})
	kept := 0
	for _, z := range zips {
		if z.path == keep {
			kept++
			continue
		}
		if kept < c.maxZips() {
			kept++
			continue
		}
		_ = os.Remove(z.path)
	}
}
