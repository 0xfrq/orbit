// Minimal Node.js HTTP service for Orbit deployments.
const http = require("node:http");
const os = require("node:os");

const port = Number(process.env.PORT || 8080);
const message = process.env.APP_MESSAGE || "Hello from Orbit";

const server = http.createServer((req, res) => {
  if (req.url === "/healthz") {
    res.writeHead(200, { "content-type": "application/json" });
    res.end(JSON.stringify({ status: "ok" }));
    return;
  }
  res.writeHead(200, { "content-type": "application/json" });
  res.end(JSON.stringify({ message, hostname: os.hostname(), service: "orbit-example-node-api" }));
});

server.listen(port, () => console.log("listening on :" + port));
