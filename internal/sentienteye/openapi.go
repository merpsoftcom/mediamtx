package sentienteye

import "fmt"

func openAPISpec(cfg Config) string {
	return fmt.Sprintf(`{
  "openapi": "3.0.3",
  "info": {
    "title": "SentientEye Recording Server API",
    "description": "REST API for SentientEye recording server (mediamtx-based). Includes SentientEye management endpoints and mediamtx-provided media URLs.",
    "version": "1.0.0"
  },
  "servers": [
    {"url": "http://localhost:%d", "description": "SentientEye API"},
    {"url": "%s", "description": "mediamtx Control API"},
    {"url": "%s", "description": "mediamtx WebRTC/WHEP"},
    {"url": "%s", "description": "mediamtx Playback"},
    {"url": "%s", "description": "mediamtx Metrics"}
  ],
  "paths": {
    "/health": {
      "get": {
        "tags": ["Health"],
        "summary": "Health check",
        "responses": {
          "200": {
            "description": "OK",
            "content": {"application/json": {"schema": {"type": "object", "properties": {"status": {"type": "string"}, "node": {"type": "string"}, "role": {"type": "string"}}}}}
          }
        }
      }
    },
    "/api/v1/status": {
      "get": {
        "tags": ["Health"],
        "summary": "Server status with active stream count and failover state",
        "responses": {
          "200": {
            "description": "OK",
            "content": {"application/json": {"schema": {"type": "object", "properties": {"status": {"type": "string"}, "nodeId": {"type": "string"}, "role": {"type": "string"}, "activeStreams": {"type": "integer"}, "failoverActive": {"type": "boolean"}}}}}
          }
        }
      }
    },
    "/api/v1/streams": {
      "get": {
        "tags": ["Streams"],
        "summary": "List active streams",
        "responses": {
          "200": {
            "description": "OK",
            "content": {"application/json": {"schema": {"type": "array", "items": {"type": "object", "properties": {"streamId": {"type": "string"}, "rtspUrl": {"type": "string"}}}}}}
          }
        }
      }
    },
    "/api/v1/streams/start": {
      "post": {
        "tags": ["Streams"],
        "summary": "Start a stream",
        "requestBody": {
          "required": true,
          "content": {"application/json": {"schema": {"type": "object", "required": ["streamId", "rtspUrl"], "properties": {"cameraId": {"type": "string"}, "streamId": {"type": "string"}, "rtspUrl": {"type": "string"}}}}}
        },
        "responses": {
          "200": {"description": "Stream started"},
          "400": {"description": "Missing required fields"},
          "500": {"description": "Failed to add path"}
        }
      }
    },
    "/api/v1/streams/stop": {
      "post": {
        "tags": ["Streams"],
        "summary": "Stop a stream",
        "requestBody": {
          "required": true,
          "content": {"application/json": {"schema": {"type": "object", "required": ["streamId"], "properties": {"streamId": {"type": "string"}, "cameraId": {"type": "string"}}}}}
        },
        "responses": {
          "200": {"description": "Stream stopped"},
          "400": {"description": "Missing streamId"},
          "500": {"description": "Failed to remove path"}
        }
      }
    },
    "/api/v1/playback/list": {
      "get": {
        "tags": ["Playback"],
        "summary": "List recorded segments for a stream",
        "parameters": [
          {"name": "streamId", "in": "query", "required": true, "schema": {"type": "string"}},
          {"name": "date", "in": "query", "required": false, "schema": {"type": "string", "format": "date"}, "description": "Filter by date (YYYY-MM-DD)"}
        ],
        "responses": {
          "200": {
            "description": "OK",
            "content": {"application/json": {"schema": {"type": "array", "items": {"type": "object", "properties": {"start": {"type": "string", "format": "date-time"}, "duration": {"type": "number"}, "url": {"type": "string"}}}}}}
          },
          "400": {"description": "Missing streamId"},
          "502": {"description": "Playback server unavailable"}
        }
      }
    },
    "/api/v1/playback/get": {
      "get": {
        "tags": ["Playback"],
        "summary": "Proxy to mediamtx playback — serves video segment data",
        "parameters": [
          {"name": "path", "in": "query", "required": true, "schema": {"type": "string"}},
          {"name": "start", "in": "query", "schema": {"type": "string", "format": "date-time"}},
          {"name": "end", "in": "query", "schema": {"type": "string", "format": "date-time"}}
        ],
        "responses": {
          "200": {"description": "Video segment data"},
          "502": {"description": "Playback server unavailable"}
        }
      }
    },
    "/whep/{streamId}/whep": {
      "post": {
        "tags": ["WebRTC"],
        "summary": "WHEP endpoint — proxied to mediamtx WebRTC",
        "description": "Initiate WebRTC playback via WHEP protocol. Proxies to mediamtx /{streamId}/whep.",
        "parameters": [
          {"name": "streamId", "in": "path", "required": true, "schema": {"type": "string"}}
        ],
        "requestBody": {
          "required": true,
          "content": {"application/sdp": {"schema": {"type": "string"}}}
        },
        "responses": {
          "201": {"description": "SDP answer", "content": {"application/sdp": {"schema": {"type": "string"}}}},
          "404": {"description": "Stream not found"}
        }
      }
    },
    "/api/v1/failover/status": {
      "get": {
        "tags": ["Failover"],
        "summary": "Get failover status",
        "responses": {"200": {"description": "Failover status"}}
      }
    },
    "/api/v1/failover/takeover": {
      "post": {
        "tags": ["Failover"],
        "summary": "Take over streams from a failed primary recorder",
        "responses": {"200": {"description": "Takeover initiated"}}
      }
    },
    "/api/v1/failover/relinquish": {
      "post": {
        "tags": ["Failover"],
        "summary": "Relinquish streams back to recovered primary",
        "responses": {"200": {"description": "Relinquished"}}
      }
    },
    "/api/v1/failover/recordings/export": {
      "get": {
        "tags": ["Failover"],
        "summary": "Export recordings as tar archive",
        "responses": {"200": {"description": "Tar stream"}}
      }
    },
    "/api/v1/recordings/import": {
      "post": {
        "tags": ["Failover"],
        "summary": "Import recordings from tar archive",
        "responses": {"200": {"description": "Import complete"}}
      }
    }
  },
  "externalDocs": {
    "description": "mediamtx native endpoints",
    "url": "%s"
  },
  "tags": [
    {"name": "Health", "description": "Health and status"},
    {"name": "Streams", "description": "Stream lifecycle management"},
    {"name": "Playback", "description": "Recording playback (proxied to mediamtx)"},
    {"name": "WebRTC", "description": "WHEP WebRTC live view (proxied to mediamtx)"},
    {"name": "Failover", "description": "Active-passive failover management"}
  ]
}`, cfg.APIPort, cfg.MediaMTXAPIAddress, cfg.MediaMTXWebRTCAddress, cfg.MediaMTXPlaybackAddress,
		// Metrics address derived from API address pattern
		cfg.MediaMTXAPIAddress,
		// External docs URL
		cfg.MediaMTXAPIAddress)
}

func swaggerHTML(cfg Config) string {
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8">
  <title>SentientEye Recording Server API</title>
  <link rel="stylesheet" href="https://unpkg.com/swagger-ui-dist@5/swagger-ui.css">
  <style>body { margin: 0; } .topbar { display: none; }</style>
</head>
<body>
  <div id="swagger-ui"></div>
  <script src="https://unpkg.com/swagger-ui-dist@5/swagger-ui-bundle.js"></script>
  <script>
    SwaggerUIBundle({
      url: "/api/v1/openapi.json",
      dom_id: '#swagger-ui',
      presets: [SwaggerUIBundle.presets.apis, SwaggerUIBundle.SwaggerUIStandalonePreset],
      layout: "BaseLayout"
    });
  </script>
</body>
</html>`)
}
