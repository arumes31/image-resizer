<div align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset=".github/assets/banner-dark.svg">
  <img src=".github/assets/banner-light.svg" width="100%" alt="Image Resizer: Resize, filter and export images locally">
</picture>
</div>

<p align="center">
  <img src="https://img.shields.io/github/actions/workflow/status/arumes31/image-resizer/build.yml?branch=main&style=flat-square&logo=github&label=build" alt="Build status">
  <img src="https://img.shields.io/github/actions/workflow/status/arumes31/image-resizer/security.yml?branch=main&style=flat-square&label=security" alt="Security audit">
  <img src="https://img.shields.io/github/actions/workflow/status/arumes31/image-resizer/lint.yml?branch=main&style=flat-square&logo=go&label=lint" alt="Lint">
  <img src="https://img.shields.io/badge/Go-1.27.4-00ADD8?style=flat-square&logo=go" alt="Go 1.27.4">
  <img src="https://img.shields.io/badge/ghcr.io-image-2496ED?style=flat-square&logo=docker" alt="Docker image on GHCR">
</p>

Drop a batch of photos into the browser, pick a size, filters and an output format, and download the results one by one, as a ZIP, or as a PDF. The same pipeline is available as an authenticated REST API for scripts. It runs as a single Go binary in a small Docker container, so your images never leave your server.

## Quick start with Docker Compose

Install Docker Compose and OpenSSL. The published `:latest` image is available for `linux/amd64`; there is no verified native arm64 image here. Run from the cloned repository:

```bash
test -e .env || (umask 077; set -o noclobber; printf 'UI_PASSWORD=%s\nAPI_KEY=%s\n' "$(openssl rand -hex 16)" "$(openssl rand -hex 32)" > .env)
docker compose up -d
```

Open <http://localhost:5000> and sign in as `admin` with the `UI_PASSWORD` in
your local `.env`. Keep that file private. The [Compose file](compose.yaml)
binds to loopback, runs the image’s unprivileged user, and keeps transient uploads
and processed files in named volumes. Do not copy the deployment to a remote
host without following the [HTTPS instructions](#-remote-access-https).

<details>
<summary>Run without Compose</summary>

Use the same `.env` file from above:

```bash
docker run -d --name image-resizer --restart unless-stopped \
  -p 127.0.0.1:5000:5000 --env-file .env \
  ghcr.io/arumes31/image-resizer:latest
```

If bind-mounting data, the container’s `app` user must be able to write to the
mounted upload and processing directories.

</details>

## 🚀 What It Does

| 🎭 Artistic | 📐 Transform | 🛠️ Utility |
| :--- | :--- | :--- |
| **Filters:** Noir, Vivid, Sepia, Invert, Grayscale | **Smart crop:** 1:1, 16:9, 4:3 | **Batch rename:** custom templates |
| **Adjustments:** brightness, contrast, saturation | **Resize:** by percent or exact pixels | **ZIP bundling:** batch downloads |
| **Effects:** pixelate, blur, sharpen, vignette | **Rotate:** 90°, 180°, 270° | **PDF export:** images to one document |
| **Overlays:** text (custom font), image watermark | **Flip:** horizontal and vertical | **EXIF strip:** remove GPS and timestamps |

Input and output formats: JPG, PNG, GIF, BMP, TIFF, WebP and ICO, plus PDF as output.

## 🏗️ How It Works

```mermaid
graph LR
    UI[Web UI] -->|multipart upload| API[Gin HTTP server]
    CLI[Scripts] -->|X-API-Key| API
    API --> SEC[Auth, CSRF, rate limit, size checks]
    SEC --> PROC[Image processor]
    PROC --> OUT[static/processed]
    OUT -->|download / ZIP| USER[User]
```

Each request is checked for authentication, size, file count and pixel count before any image is decoded. A bounded worker pool processes the images, writes them under random names, and an hourly cleanup job removes uploads after 1 hour and results after 12 hours.

## 🔒 Remote Access (HTTPS)

- **Reverse proxy (recommended):** keep the container bound to `127.0.0.1` (or an internal Docker network) and terminate HTTPS in Caddy, nginx, Traefik or similar. Set `TRUSTED_PROXIES` to the proxy address so per-client rate limiting sees real client IPs.
- **Built-in TLS:** mount a certificate and key and set `TLS_CERT_FILE` and `TLS_KEY_FILE`; the server then serves HTTPS only (TLS 1.2+) on `PORT`. Create the private `.env` file from Quick start first.
  ```bash
  docker run -p 5000:5000 -v /etc/ssl/resizer:/certs:ro \
    -e TLS_CERT_FILE=/certs/fullchain.pem -e TLS_KEY_FILE=/certs/privkey.pem \
    --env-file .env \
    ghcr.io/arumes31/image-resizer:latest
  ```

## 🔨 Development

```bash
go run ./cmd/server
```

Requires Go 1.27.4+ and a C toolchain (WebP support uses CGO). Open `http://localhost:5000`.

## ⚙️ Configuration

| Variable | Default | Description |
| :--- | :--- | :--- |
| `API_KEY` | *(unset)* | Key for `/api/v1/*`. Must be at least 32 characters. If unset, the API rejects all requests. The old built-in default key is refused at startup. |
| `UI_PASSWORD` | *(unset)* | Enables HTTP Basic auth for the web UI and downloads. Strongly recommended for anything reachable from the internet (or put the UI behind an authenticating reverse proxy). |
| `UI_USERNAME` | `admin` | Username for `UI_PASSWORD`. |
| `MAX_UPLOAD_MB` | `32` | Maximum request body size per upload request. |
| `MAX_FILES_PER_REQUEST` | `20` | Maximum number of images per request (`0` = unlimited). |
| `RATE_LIMIT_PER_MINUTE` | `30` | Upload requests allowed per client IP per minute (`0` = disabled). |
| `MAX_CONCURRENT_JOBS` | number of CPUs | Images processed at the same time across all requests. |
| `TRUSTED_PROXIES` | *(none)* | Comma-separated proxy IPs/CIDRs whose `X-Forwarded-For` is trusted for client IP detection. |
| `UPLOAD_FOLDER` / `PROCESSED_FOLDER` | `static/uploads` / `static/processed` | Storage directories. |
| `PORT` | `5000` | Listen port. |
| `TLS_CERT_FILE` / `TLS_KEY_FILE` | *(unset)* | PEM certificate and key. When both are set the server serves HTTPS instead of HTTP. Setting only one is a startup error. |

Uploads through the web UI are CSRF-protected: browsers must send `Sec-Fetch-Site: same-origin`, and clients that do not send `Sec-Fetch-Site` must send an `X-Requested-With` header. Scripts should use the Developer API instead. `/download-all` archives are limited to 100 distinct files and 512 MB in total.

## 🧑‍💻 Developer API

The suite includes a secure REST API for headless automation.

**Authentication:**
All API endpoints require an API key passed via the HTTP headers.
- **Header:** `X-API-Key`
- **Value:** Your configured secure key.

### Endpoints

#### 1. System Status
- **Method:** `GET`
- **Path:** `/api/v1/status`
- **Description:** Check system health and current API version.
- **Response:**
  ```json
  {
    "status": "operational",
    "version": "v2.0.0-go"
  }
  ```

#### 2. Process Images
- **Method:** `POST`
- **Path:** `/api/v1/process`
- **Content-Type:** `multipart/form-data`
- **Description:** Upload one or more images and apply various transformations, filters, and optimizations.

**Form Parameters:**

| Parameter | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `files[]` | File | - | **(Required)** Images to process. Allowed: jpg, png, gif, bmp, tiff, webp, ico |
| `operation` | String | `percentage` | The resize operation: `percentage` or `fill` |
| `percentage` | Integer | `100` | Scale percentage (max: 500) |
| `width` | Integer | `0` | Target width in pixels (max: 10000) |
| `height` | Integer | `0` | Target height in pixels (max: 10000) |
| `quality` | Integer | `85` | Output image quality (1-100) |
| `rotation` | Integer | `0` | Degrees to rotate: `0`, `90`, `180`, `270` |
| `brightness` | Float | `0` | Adjust brightness |
| `contrast` | Float | `0` | Adjust contrast |
| `saturation` | Float | `0` | Adjust saturation |
| `pixelate` | Integer | `0` | Pixelation factor |
| `watermark` | File | - | Image file to use as a watermark overlay |
| `format` | String | `jpg` | Output format: `jpg`, `jpeg`, `png`, `gif`, `bmp`, `tiff`, `webp`, `ico`, `pdf` |
| `resize_method` | String | - | Resampling method |
| `flip` | String | - | Flip direction: `horizontal`, `vertical` |
| `filters[]` | String Array| - | Array of filters (e.g., Noir, Vivid, Sepia) |
| `text_overlay` | String | - | Text to render over the image |
| `text_color` | String | - | Hex color code for the text overlay |
| `strip_exif` | String | - | Set to `on` to remove EXIF metadata |
| `copyright` | String | - | Copyright text to embed in metadata |
| `crop` | String | - | Crop aspect ratio |
| `vignette` | String | - | Set to `on` to apply a vignette effect |
| `rename_template`| String | - | Template for renaming output files (`{name}` = original name). Must not contain `/`, `\` or `..`; other characters outside `A-Za-z0-9._-` become `_`. |

**Responses:**

*Success (200 OK):*
```json
{
  "results": [
    {
      "originalName": "photo.jpg",
      "processedName": "processed_photo_3f9c2b7e8a1d4c6f9e0b2a4d6c8e0f12.jpg",
      "downloadUrl": "/api/v1/download/processed_photo_3f9c2b7e8a1d4c6f9e0b2a4d6c8e0f12.jpg",
      "originalSize": "4000x3000",
      "newSize": "2000x1500"
    }
  ]
}
```

*Partial Failure (200 OK):*
If some files fail but others succeed, the response includes both `results` and `errors` arrays.

*Unprocessable Entity (422 Unprocessable Entity):*
Returned if all uploaded files fail to process. Includes an `errors` array.

*Bad Request (400 Bad Request):*
Returned for invalid form data, unallowed file extensions or formats, invalid rename templates, or too many files.

*Payload Too Large (413) / Too Many Requests (429):*
Returned when the request body exceeds `MAX_UPLOAD_MB`, a PDF would exceed the 64 MiB intermediate-image budget, or the per-IP rate limit is hit. When all processing slots are occupied, the server declines new work before parsing the upload and returns 503 with `Retry-After`.

#### 3. Download API results

Fetch each returned `downloadUrl` with the same `X-API-Key` header. For an archive, use
`GET /api/v1/download-all?files=<comma-separated processed names>` with the API key.
API results are not served by the web UI routes. UI previews and downloads still use
`/processed/<processedName>` and `/download/<processedName>` for results processed in the UI.

Existing result links from before this separation are intentionally no longer served because
their origin cannot be determined. Reprocess the input to get a new link. These temporary
files remain subject to the existing cleanup interval.

## 🔒 Security & Privacy
- **Privacy:** One-click EXIF stripping removes metadata (GPS, Timestamps).
- **Safety:** Constant-time comparison for API keys; request body cap, file count limit, per-IP rate limit and processing concurrency limit; images over 40 megapixels (input or output) are rejected before decoding to prevent decompression bombs.
- **Isolation:** Uploads and outputs use random, unguessable names; rename templates cannot introduce path components.
- **Automatic Cleanup:** A background worker runs hourly to purge uploaded source images older than 1 hour and processed images older than 12 hours.
- **Audited:** Scanned with `gosec` and `govulncheck` on every commit.

## 🛠️ Tech Stack

- **Backend:** [Go](https://go.dev/) 1.27.4 + [Gin](https://gin-gonic.com/)
- **Processing:** [imaging](https://github.com/disintegration/imaging), [freetype](https://github.com/golang/freetype), [gofpdf](https://github.com/jung-kurt/gofpdf), [chai2010/webp](https://github.com/chai2010/webp) (CGO), [go-ico](https://github.com/sergeymakinen/go-ico)
- **Frontend:** vanilla HTML, CSS and JavaScript, no external CDNs
- **DevOps:** GitHub Actions, multi-stage Alpine Docker image, [gosec](https://github.com/securego/gosec), [govulncheck](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck), CodeQL, gitleaks
