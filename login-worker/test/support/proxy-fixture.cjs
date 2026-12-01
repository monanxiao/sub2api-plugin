"use strict";
const http = require("node:http");
const net = require("node:net");

async function start(server) {
  const sockets = new Set();
  server.on("connection", (socket) => {
    sockets.add(socket);
    socket.on("close", () => sockets.delete(socket));
  });
  await new Promise((resolve, reject) => {
    server.once("error", reject);
    server.listen(0, "127.0.0.1", () => {
      server.off("error", reject);
      resolve();
    });
  });
  const { port } = server.address();
  return {
    port,
    origin: `http://127.0.0.1:${port}`,
    close: async () => {
      const closed = new Promise((resolve) => server.close(resolve));
      for (const socket of sockets) socket.destroy();
      await closed;
    },
  };
}

function bridge(source, destination, head) {
  source.on("error", () => destination.destroy());
  destination.on("error", () => source.destroy());
  source.on("close", () => destination.destroy());
  destination.on("close", () => source.destroy());
  if (head?.length) destination.write(head);
  source.pipe(destination).pipe(source);
}

// Forward only to the local target explicitly passed by each test.
async function startHTTPProxy({ targetOrigin, username, password }) {
  const target = new URL(targetOrigin);
  const expectedAuth = `Basic ${Buffer.from(`${username}:${password}`).toString("base64")}`;
  const hits = [];
  const server = http.createServer((req, res) => {
    const authenticated = req.headers["proxy-authorization"] === expectedAuth;
    hits.push({ method: req.method, url: req.url, authenticated });
    if (!authenticated) {
      res.writeHead(407, { "Proxy-Authenticate": 'Basic realm="fixture"' });
      return res.end();
    }
    const requested = new URL(req.url, target);
    if (requested.origin !== target.origin) return res.writeHead(403).end();
    const headers = { ...req.headers, host: target.host };
    delete headers["proxy-authorization"];
    delete headers["proxy-connection"];
    const outgoing = http.request(
      requested,
      { method: req.method, headers },
      (incoming) => {
        res.writeHead(incoming.statusCode, incoming.headers);
        incoming.pipe(res);
      },
    );
    outgoing.on("error", () => res.writeHead(502).end());
    res.on("close", () => outgoing.destroy());
    req.pipe(outgoing);
  });
  server.on("connect", (req, source, head) => {
    const authenticated = req.headers["proxy-authorization"] === expectedAuth;
    hits.push({ method: req.method, url: req.url, authenticated });
    if (!authenticated) {
      return source.end(
        'HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm="fixture"\r\nContent-Length: 0\r\n\r\n',
      );
    }
    if (req.url !== target.host)
      return source.end("HTTP/1.1 403 Forbidden\r\n\r\n");
    const destination = net.connect({
      host: target.hostname,
      port: Number(target.port),
    });
    source.on("error", () => destination.destroy());
    destination.on("error", () => source.destroy());
    destination.once("connect", () => {
      source.write("HTTP/1.1 200 Connection Established\r\n\r\n");
      bridge(source, destination, head);
    });
  });
  return { ...(await start(server)), hits };
}

// This fixture accepts exactly one test destination and requires RFC 1929 auth.
async function startSOCKSProxy({
  targetOrigin,
  username,
  password,
  domain = "fixture.test",
}) {
  const target = new URL(targetOrigin);
  const hits = [];
  const server = net.createServer((source) => {
    let buffered = Buffer.alloc(0);
    let stage = "handshake";
    source.on("error", () => source.destroy());
    source.on("data", consume);
    function consume(chunk) {
      buffered = Buffer.concat([buffered, chunk]);
      if (stage === "handshake") {
        if (buffered.length < 2 || buffered.length < 2 + buffered[1]) return;
        const count = buffered[1];
        if (buffered[0] !== 5 || !buffered.subarray(2, 2 + count).includes(2))
          return source.end(Buffer.from([5, 255]));
        buffered = buffered.subarray(2 + count);
        stage = "auth";
        source.write(Buffer.from([5, 2]));
      }
      if (stage === "auth") {
        if (buffered.length < 2 || buffered.length < 3 + buffered[1]) return;
        const nameEnd = 2 + buffered[1];
        const secretEnd = nameEnd + 1 + buffered[nameEnd];
        if (buffered.length < secretEnd) return;
        const authenticated =
          buffered[0] === 1 &&
          buffered.toString("utf8", 2, nameEnd) === username &&
          buffered.toString("utf8", nameEnd + 1, secretEnd) === password;
        hits.push({ stage: "auth", authenticated });
        if (!authenticated) return source.end(Buffer.from([1, 1]));
        buffered = buffered.subarray(secretEnd);
        stage = "connect";
        source.write(Buffer.from([1, 0]));
      }
      if (stage !== "connect" || buffered.length < 5) return;
      const addressType = buffered[3];
      if (
        buffered[0] !== 5 ||
        buffered[1] !== 1 ||
        ![1, 3].includes(addressType)
      )
        return source.end(Buffer.from([5, 8, 0, 1, 0, 0, 0, 0, 0, 0]));
      const addressEnd = addressType === 1 ? 8 : 5 + buffered[4];
      if (buffered.length < addressEnd + 2) return;
      const host =
        addressType === 1
          ? [...buffered.subarray(4, 8)].join(".")
          : buffered.toString("utf8", 5, addressEnd);
      const port = buffered.readUInt16BE(addressEnd);
      hits.push({ stage: "connect", host, port });
      if (
        (host !== target.hostname && host !== domain) ||
        port !== Number(target.port)
      )
        return source.end(Buffer.from([5, 2, 0, 1, 0, 0, 0, 0, 0, 0]));
      const head = buffered.subarray(addressEnd + 2);
      source.off("data", consume);
      source.pause();
      const destination = net.connect({ host: target.hostname, port });
      source.on("close", () => destination.destroy());
      destination.on("error", () => source.destroy());
      destination.once("connect", () => {
        source.write(Buffer.from([5, 0, 0, 1, 127, 0, 0, 1, 0, 0]));
        bridge(source, destination, head);
        source.resume();
      });
    }
  });
  return { ...(await start(server)), hits };
}

module.exports = { start, startHTTPProxy, startSOCKSProxy };
