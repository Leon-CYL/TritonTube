package web

const indexHTML = `
<!DOCTYPE html>
<html>
  <head>
    <meta charset="UTF-8" />
    <title>TritonTube</title>
  </head>
  <body>
    <h1>Welcome to TritonTube</h1>
    <h2>Upload an MP4 Video</h2>
    <form action="/upload" method="post" enctype="multipart/form-data">
      <input type="file" name="file" accept="video/mp4" required />
      <input type="submit" value="Upload" />
    </form>
    <h2>Watchlist</h2>
    <ul>
      {{range .}}
      <li>
        <a href="/videos/{{.EscapedId}}">{{.Id}} ({{.UploadTime}})</a>
      </li>
      {{else}}
      <li>No videos uploaded yet.</li>
      {{end}}
    </ul>
  </body>
</html>
`

const videoHTML = `
<!DOCTYPE html>
<html>
  <head>
    <meta charset="UTF-8" />
    <title>{{.Id}} - TritonTube</title>
    <script src="https://cdn.dashjs.org/latest/dash.all.min.js"></script>
  </head>
  <body>
    <h1>{{.Id}}</h1>
	  <p>Uploaded at: {{.UploadedAt}}</p>

    <video id="dashPlayer" controls style="width: 640px; height: 360px"></video>
    <script>
      var url = {{.ManifestURL}};
      var player = dashjs.MediaPlayer().create();
      player.initialize(document.querySelector("#dashPlayer"), url, false);
    </script>

    <p><a href="/">Back to Home</a></p>
  </body>
</html>
`

const jobStatusHTML = `
<!DOCTYPE html>
<html>
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <title>Upload Status - TritonTube</title>

    {{if eq .Status "UPLOADING"}}
    <meta http-equiv="refresh" content="2">
    {{end}}

    <style>
        body {
            font-family: Arial, sans-serif;
            max-width: 600px;
            overflow-wrap: anywhere;
            margin: 80px auto;
            padding: 20px;
        }

        .status {
            padding: 20px;
            border: 1px solid #ddd;
            border-radius: 8px;
        }

        .processing { color: #b45309; }
        .ready { color: #15803d; }
        .failed { color: #dc2626; }

        progress {
            width: 100%;
        }
    </style>
</head>
<body>
    <h1>Upload Status</h1>
    <h2>{{.VideoID}}</h2>

    <div class="status">
        {{if eq .Status "UPLOADING"}}
            <h3 class="processing">Processing</h3>
            <progress aria-label="Video processing"></progress>
            <p>Your video is queued or being processed.</p>
            <p>This page updates automatically.</p>

        {{else if eq .Status "READY"}}
            <h3 class="ready">Video is ready</h3>
            <p>Your video has been processed successfully.</p>
            <a href="{{.VideoURL}}">Watch video</a>

        {{else if eq .Status "FAILED"}}
            <h3 class="failed">Upload failed</h3>
            <p>Your video could not be processed.</p>

        {{else}}
            <p>Unknown job status.</p>
        {{end}}
    </div>

    <p><a href="/">Back to homepage</a></p>
</body>
</html>
`
