import image from '@ohos.multimedia.image';
import socket from '@ohos.net.socket';
import util from '@ohos.util';
import { UiTestBackend } from './UiTestBackend';

function frameBytes(jpeg: ArrayBuffer, width: number, height: number): ArrayBuffer {
  const header = new util.TextEncoder().encodeInto('--vilox\r\nContent-Type: image/jpeg\r\nContent-Length: ' +
    String(jpeg.byteLength) + '\r\nX-Vilox-Input-Width: ' + String(width) +
    '\r\nX-Vilox-Input-Height: ' + String(height) + '\r\n\r\n');
  const bytes = new ArrayBuffer(header.byteLength + jpeg.byteLength + 2);
  const output = new Uint8Array(bytes);
  output.set(header, 0);
  output.set(new Uint8Array(jpeg), header.byteLength);
  output[header.byteLength + jpeg.byteLength] = 13;
  output[header.byteLength + jpeg.byteLength + 1] = 10;
  return bytes;
}

async function encodedFrame(png: ArrayBuffer, maxSide: number): Promise<ArrayBuffer> {
  const source = image.createImageSource(png);
  let pixel: image.PixelMap | undefined;
  let packer: image.ImagePacker | undefined;
  try {
    const info = await source.getImageInfo();
    const width = info.size.width;
    const height = info.size.height;
    if (!Number.isSafeInteger(width) || !Number.isSafeInteger(height) || width < 1 || height < 1 ||
      width > 8192 || height > 8192) {
      throw new Error('mjpeg screenshot geometry invalid');
    }
    const scale = Math.min(1, maxSide / Math.max(width, height));
    const targetWidth = Math.max(1, Math.round(width * scale));
    const targetHeight = Math.max(1, Math.round(height * scale));
    pixel = await source.createPixelMap({ desiredSize: { width: targetWidth, height: targetHeight },
      desiredPixelFormat: image.PixelMapFormat.RGBA_8888 });
    packer = image.createImagePacker();
    const jpeg = await packer.packToData(pixel, { format: 'image/jpeg', quality: 70 });
    // Keep the unscaled input axes with this capture, including when a
    // pending portrait frame is replaced by a landscape frame.
    return frameBytes(jpeg, width, height);
  } finally {
    try {
      if (packer !== undefined) { await packer.release(); }
    } finally {
      try {
        if (pixel !== undefined) { await pixel.release(); }
      } finally { await source.release(); }
    }
  }
}

class MjpegClient {
  private connection: socket.TCPSocketConnection;
  private interval: number;
  readonly maxSide: number;
  private ready: boolean = false;
  private sending: boolean = false;
  private pending?: ArrayBuffer;
  private next: number = 0;
  private closed: boolean = false;
  private onClose: () => void;

  constructor(connection: socket.TCPSocketConnection, fps: number, maxSide: number, onClose: () => void) {
    this.connection = connection;
    this.interval = 1000 / fps;
    this.maxSide = maxSide;
    this.onClose = onClose;
  }

  start(): void {
    this.connection.send({ data: 'HTTP/1.1 200 OK\r\nContent-Type: multipart/x-mixed-replace; boundary=vilox\r\n' +
      'Cache-Control: no-store\r\nConnection: close\r\n\r\n' }).then((): void => {
      this.ready = true;
      this.pump();
    }).catch((): void => this.close());
  }

  due(now: number): boolean {
    if (this.closed || now < this.next) { return false; }
    this.next = now + this.interval;
    return true;
  }

  enqueue(frame: ArrayBuffer): void {
    if (this.closed) { return; }
    this.pending = frame;
    this.pump();
  }

  close(): void {
    if (this.closed) { return; }
    this.closed = true;
    this.pending = undefined;
    this.onClose();
    this.connection.close().catch((): void => {});
  }

  private pump(): void {
    if (this.closed || !this.ready || this.sending || this.pending === undefined) { return; }
    const frame = this.pending;
    this.pending = undefined;
    this.sending = true;
    this.connection.send({ data: frame }).then((): void => {
      this.sending = false;
      this.pump();
    }).catch((): void => this.close());
  }
}

export class MjpegStream {
  private driver: UiTestBackend;
  private clients: Map<number, MjpegClient> = new Map<number, MjpegClient>();
  private sequence: number = 0;
  private running: boolean = false;
  private epoch: number = 0;
  private encoding: Set<number> = new Set<number>();

  constructor(driver: UiTestBackend) {
    this.driver = driver;
  }

  add(connection: socket.TCPSocketConnection, fps: number, maxSide: number): void {
    const id = ++this.sequence;
    const client = new MjpegClient(connection, fps, maxSide, (): void => {
      this.clients.delete(id);
      if (this.clients.size === 0) {
        this.running = false;
        this.encoding.clear();
        this.epoch += 1;
      }
    });
    connection.on('close', (): void => client.close());
    connection.on('error', (): void => client.close());
    this.clients.set(id, client);
    client.start();
    if (!this.running) {
      this.running = true;
      this.epoch += 1;
      this.capture(this.epoch);
    }
  }

  close(): void {
    this.clients.forEach((client: MjpegClient): void => client.close());
  }

  private capture(token: number): void {
    if (token !== this.epoch) { return; }
    if (!this.running || this.clients.size === 0) {
      this.running = false;
      return;
    }
    const started = Date.now();
    // Snapshot recipients before the read. A newly connected client waits
    // for its own first frame. Busy sizes skip this cycle independently.
    const groups = new Map<number, Array<MjpegClient>>();
    for (const client of Array.from(this.clients.values())) {
      if (this.encoding.has(client.maxSide) || !client.due(started)) { continue; }
      const group = groups.get(client.maxSide);
      if (group === undefined) { groups.set(client.maxSide, [client]); }
      else { group.push(client); }
    }
    const next = (): void => {
      if (token === this.epoch && this.running) {
        setTimeout((): void => this.capture(token), 1000 / 15);
      }
    };
    if (groups.size === 0) { next(); return; }
    // tryPreview yields to queued operations on both UiTest backends.
    this.driver.previewScreenshot().then((png: ArrayBuffer | undefined): void => {
      if (png === undefined || token !== this.epoch) { return; }
      groups.forEach((clients: Array<MjpegClient>, size: number): void => {
        this.encode(token, png, size, clients);
      });
    }).catch((): void => {
      // A failed preview drops only this frame.
    }).finally(next);
  }

  private async encode(token: number, png: ArrayBuffer, size: number, clients: Array<MjpegClient>): Promise<void> {
    this.encoding.add(size);
    try {
      const frame = await encodedFrame(png, size);
      if (token !== this.epoch) { return; }
      for (const client of clients) { client.enqueue(frame); }
    } catch (_) {
      // A failed encode drops this size's frame.
    } finally {
      if (token === this.epoch) { this.encoding.delete(size); }
    }
  }
}
