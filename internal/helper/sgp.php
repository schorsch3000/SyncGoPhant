<?php
// SyncGoPhant helper 0.6.0, built from helper/ (do not edit; see doc/development.md).
// Compatible with PHP 7.4 and 8.x. Requires ext-openssl.
//
// All requests and responses are encrypted envelopes (AES-256-GCM, keys
// derived per request with HKDF-SHA256). Requests that don't decrypt get a 404.
// The configuration is at the end of this file.

declare(strict_types=1);

namespace SyncGoPhant\Helper {

/**
 * Request handling: authenticate the envelope, check replay and version,
 * dispatch the op.
 */
final class App
{
    /** @var array<string, class-string<Operation>> */
    private const OPS = [
        'info' => InfoOp::class,
        'manifest' => ManifestOp::class,
        'get' => GetOp::class,
        'put' => PutOp::class,
        'upload' => UploadOp::class,
        'delete' => DeleteOp::class,
        'mkdir' => MkdirOp::class,
        'read' => ReadOp::class,
        'echo' => EchoOp::class,
        'trash_list' => TrashListOp::class,
        'trash_get' => TrashGetOp::class,
        'journal' => JournalOp::class,
        'locks' => LocksOp::class,
        'lock' => LockOp::class,
        'key' => KeyOp::class,
        'self_update' => SelfUpdateOp::class,
    ];

    /** Ops any sgp version may call: info never changes, self_update has its own protocol version. */
    private const UNVERSIONED = ['info', 'self_update'];

    public static function run(Config $config): void
    {
        if (!extension_loaded('openssl') || !function_exists('hash_hkdf')) {
            header('Content-Type: text/plain');
            echo 'SGP-NO-OPENSSL';
            exit;
        }
        if (Env::server('REQUEST_METHOD') !== 'POST') {
            Env::notFound();
        }
        if (!$config->allowHttp && !Env::isHttps()) {
            Env::notFound();
        }
        if ($config->allowIps !== [] && !in_array(Env::server('REMOTE_ADDR'), $config->allowIps, true)) {
            Env::notFound();
        }

        // Multipart mode (for firewalls that block octet-stream bodies): the
        // envelope arrives as the uploaded file "f".
        $file = $_FILES['f'] ?? null;
        $upload = is_array($file) ? ($file['tmp_name'] ?? null) : null;
        $stdin = is_string($upload) && is_uploaded_file($upload) ? fopen($upload, 'rb') : fopen('php://input', 'rb');
        if ($stdin === false) {
            Env::notFound();
        }
        try {
            $magic = Envelope::readExact($stdin, 5);
            if (substr($magic, 0, 4) !== 'SGP1') {
                Env::notFound();
            }
            $keyId = Envelope::readExact($stdin, ord($magic[4]));
            $salt = Envelope::readExact($stdin, 16);
            $keys = Keys::all($config);
            if (!isset($keys[$keyId])) {
                Env::notFound();
            }
            $secret = (string) base64_decode($keys[$keyId], true);
            $pre = $magic . $keyId . $salt;
            $req = new Opener($stdin, $secret, $salt, $pre, 'sgp req');
            [$first, $final] = $req->frame();
            $hdr = json_decode($first, true);
            if ($final || !is_array($hdr)) {
                Env::notFound();
            }
        } catch (HelperError $e) {
            Env::notFound();
        }

        // Authenticated from here on.
        @set_time_limit(0);
        while (ob_get_level() > 0) {
            ob_end_clean();
        }
        @ini_set('zlib.output_compression', '0');
        header('Content-Type: application/octet-stream');
        header('Cache-Control: no-store');
        header('X-Accel-Buffering: no');
        $output = fopen('php://output', 'wb');
        if ($output === false) {
            exit;
        }
        $out = new Sealer($output, $secret, $salt, $pre, 'sgp resp');
        $h = new Params($hdr);

        try {
            $paths = new Paths($config);
            ReplayGuard::check($paths, $salt, $h->int('time'));
            $op = $h->str('op');
            if (!isset(self::OPS[$op])) {
                throw new HelperError('op', 'unknown op: ' . $op);
            }
            if (!in_array($op, self::UNVERSIONED, true)) {
                self::checkVersion($h->str('v'));
            }
            $params = $hdr['params'] ?? [];
            $class = self::OPS[$op];
            (new $class())->run(
                new Context($config, $paths, $keyId),
                new Params(is_array($params) ? $params : []),
                new Input($req, $h->bool('gzip')),
                $out
            );
        } catch (\Throwable $e) {
            if ($out->started) {
                // Header already sent: end without a final frame, the client sees a truncated stream.
                exit;
            }
            $out->header(['ok' => false, 'code' => $e instanceof HelperError ? $e->codeName : 'internal', 'error' => $e->getMessage()]);
            $out->close();
        }
    }

    /**
     * sgp and the helper are released together: everything except info and
     * self_update requires the exact same version.
     */
    public static function checkVersion(string $client): void
    {
        if ($client === Sgp::VERSION) {
            return;
        }
        if ($client === '' || version_compare($client, Sgp::VERSION, '<')) {
            throw new HelperError('version', 'sgp ' . ($client === '' ? 'before 0.4.0' : $client)
                . ' does not match the helper ' . Sgp::VERSION . ' on the server: update sgp');
        }
        throw new HelperError('version', 'sgp ' . $client . ' does not match the helper ' . Sgp::VERSION
            . ' on the server: run sgp helper update');
    }
}

/**
 * A stream of bytes.
 */
interface ByteSource
{
    /**
     * Returns up to $n bytes, '' at the end of the stream.
     */
    public function read(int $n): string;
}

/**
 * The rendered configuration of a helper.
 */
final class Config
{
    /** @var array<string, string> key id => base64 secret */
    public array $keys;

    /** Jail; '' = directory of the helper file. */
    public string $root;

    /** Relative to the helper's directory, or absolute. */
    public string $dataDir;

    public bool $allowHttp;

    /** @var list<string> empty = any */
    public array $allowIps;

    /** Absolute path of the helper file itself. */
    public string $file;

    /**
     * @param array<string, string> $keys
     * @param list<string>          $allowIps
     */
    public function __construct(array $keys, string $root, string $dataDir, bool $allowHttp, array $allowIps, string $file)
    {
        $this->keys = $keys;
        $this->root = $root;
        $this->dataDir = $dataDir;
        $this->allowHttp = $allowHttp;
        $this->allowIps = $allowIps;
        $this->file = $file;
    }

    /**
     * Reads the SGP_* constants of the rendered config block.
     */
    public static function fromConstants(string $file): self
    {
        return new self(\SGP_KEYS, \SGP_ROOT, \SGP_DATA_DIR, \SGP_ALLOW_HTTP, array_values(array_filter(\SGP_ALLOW_IPS, 'is_string')), $file);
    }

    /**
     * The data dir as an absolute path (not resolved).
     */
    public function dataPath(): string
    {
        $data = $this->dataDir;
        if ($data === '' || $data[0] !== '/') {
            $data = dirname($this->file) . '/' . $data;
        }

        return $data;
    }
}

/**
 * Everything an operation needs for one request.
 */
final class Context
{
    public Config $config;

    public Paths $paths;

    /** Key id of the authenticated client. */
    public string $user;

    public Journal $journal;

    public Trash $trash;

    public Store $store;

    public function __construct(Config $config, Paths $paths, string $user)
    {
        $this->config = $config;
        $this->paths = $paths;
        $this->user = $user;
        $this->journal = new Journal($paths, $user);
        $this->trash = new Trash($paths);
        $this->store = new Store($paths, $this->trash, $this->journal);
    }
}

/**
 * The PHP and web server environment.
 */
final class Env
{
    /**
     * Converts php.ini sizes like "8M" to bytes.
     */
    public static function iniBytes(string $v): int
    {
        $v = trim($v);
        if ($v === '') {
            return 0;
        }
        $n = (float) $v;
        switch (strtolower(substr($v, -1))) {
            case 'g':
                $n *= 1024;
                // no break
            case 'm':
                $n *= 1024;
                // no break
            case 'k':
                $n *= 1024;
        }

        return (int) $n;
    }

    public static function ini(string $name): string
    {
        $v = ini_get($name);

        return $v === false ? '' : $v;
    }

    public static function server(string $name): string
    {
        $v = $_SERVER[$name] ?? '';

        return is_scalar($v) ? (string) $v : '';
    }

    public static function isHttps(): bool
    {
        $https = strtolower(self::server('HTTPS'));
        if ($https !== '' && $https !== 'off') {
            return true;
        }
        if ((int) self::server('SERVER_PORT') === 443) {
            return true;
        }

        return strtolower(self::server('HTTP_X_FORWARDED_PROTO')) === 'https';
    }

    /**
     * Answers like a missing page: unauthenticated requests learn nothing.
     *
     * @return never
     */
    public static function notFound(): void
    {
        if (!headers_sent()) {
            http_response_code(404);
            header('Content-Type: text/html; charset=utf-8');
        }
        echo "<!DOCTYPE html>\n<html><head><title>404 Not Found</title></head><body><h1>Not Found</h1></body></html>\n";
        exit;
    }
}

/**
 * Shared parts of the encrypted envelope: "SGP1" | u8 len | key id | salt[16],
 * then frames of u32 length (bit 31 = final) + AES-256-GCM ciphertext + tag.
 * Keys are HKDF-SHA256(secret, salt, info), the nonce is the frame index and
 * the AAD binds the preamble, the index and the final flag.
 */
final class Envelope
{
    /**
     * @param resource $fh
     */
    public static function readExact($fh, int $n): string
    {
        $out = '';
        while (strlen($out) < $n) {
            $chunk = fread($fh, max(1, $n - strlen($out)));
            if ($chunk === false || $chunk === '') {
                throw new HelperError('truncated', 'unexpected end of input');
            }
            $out .= $chunk;
        }

        return $out;
    }

    public static function nonce(int $idx): string
    {
        return "\0\0\0\0" . pack('J', $idx);
    }

    public static function aad(string $pre, int $idx, bool $final): string
    {
        return $pre . pack('J', $idx) . ($final ? "\1" : "\0");
    }

    public static function key(string $secret, string $salt, string $info): string
    {
        return hash_hkdf('sha256', $secret, 32, $info, $salt);
    }
}

/**
 * An exclusive flock on a guarded lock file in the data dir.
 */
final class FileLock
{
    /** @var resource */
    private $fh;

    public function __construct(Paths $paths, string $name)
    {
        $fh = fopen($paths->data . '/' . $name . '.lock.php', 'c');
        if ($fh === false) {
            throw new HelperError('io', 'cannot open lock');
        }
        flock($fh, LOCK_EX);
        $st = fstat($fh);
        if ($st !== false && $st['size'] === 0) {
            fwrite($fh, Sgp::GUARD);
        }
        $this->fh = $fh;
    }

    public function release(): void
    {
        flock($this->fh, LOCK_UN);
        fclose($this->fh);
    }

    /**
     * Runs $fn while holding the lock.
     *
     * @template T
     *
     * @param callable(): T $fn
     *
     * @return T
     */
    public static function with(Paths $paths, string $name, callable $fn)
    {
        $lock = new self($paths, $name);
        try {
            return $fn();
        } finally {
            $lock->release();
        }
    }
}

/**
 * File system helpers. Symlinks are never followed.
 */
final class Fs
{
    /**
     * Entry type from a stat result: d, f, l (symlink) or o (other).
     *
     * @param array<int|string, int> $st
     */
    public static function statType(array $st): string
    {
        $t = $st['mode'] & 0170000;
        if ($t === 0040000) {
            return 'd';
        }
        if ($t === 0100000) {
            return 'f';
        }
        if ($t === 0120000) {
            return 'l';
        }

        return 'o';
    }

    /**
     * The content hash of a symlink: 'l:' + sha1 of the target.
     */
    public static function linkHash(string $target): string
    {
        return 'l:' . sha1($target);
    }

    /**
     * What is at $abs now: '-' if nothing, 'dir' for a directory, the link
     * hash for a symlink, 'other' for anything else that isn't a regular
     * file, else the sha1.
     */
    public static function current(string $abs): string
    {
        clearstatcache(true, $abs);
        $st = @lstat($abs);
        if ($st === false) {
            return '-';
        }
        $t = self::statType($st);
        if ($t === 'd') {
            return 'dir';
        }
        if ($t === 'l') {
            $target = @readlink($abs);
            if ($target === false) {
                throw new HelperError('io', 'cannot read symlink');
            }

            return self::linkHash($target);
        }
        if ($t !== 'f') {
            return 'other';
        }
        $h = @sha1_file($abs);
        if ($h === false) {
            throw new HelperError('io', 'cannot read file');
        }

        return $h;
    }

    /**
     * Creates a temp file next to $abs.
     *
     * @return array{0: string, 1: resource}
     */
    public static function tmpFor(string $abs): array
    {
        for ($i = 0; $i < 5; ++$i) {
            $tmp = self::tmpName($abs);
            $fh = @fopen($tmp, 'xb');
            if ($fh !== false) {
                return [$tmp, $fh];
            }
        }
        throw new HelperError('io', 'cannot create temp file');
    }

    /**
     * Creates a symlink with a temporary name next to $abs.
     */
    public static function tmpLink(string $abs, string $target): string
    {
        if (!self::funcAvailable('symlink')) {
            throw new HelperError('unsupported', 'symlink() is not available on this server');
        }
        for ($i = 0; $i < 5; ++$i) {
            $tmp = self::tmpName($abs);
            if (@symlink($target, $tmp)) {
                return $tmp;
            }
        }
        throw new HelperError('io', 'cannot create symlink');
    }

    private static function tmpName(string $abs): string
    {
        return dirname($abs) . '/.' . basename($abs) . '.sgp-tmp-' . bin2hex(random_bytes(4));
    }

    /**
     * Removes a directory tree without following symlinks.
     */
    public static function rmtree(string $dir): void
    {
        foreach (self::names($dir) as $n) {
            $p = $dir . '/' . $n;
            if (is_dir($p) && !is_link($p)) {
                self::rmtree($p);
            } else {
                @unlink($p);
            }
        }
        @rmdir($dir);
    }

    /**
     * Directory entries without . and ..; [] if unreadable.
     *
     * @return list<string>
     */
    public static function names(string $dir): array
    {
        $names = @scandir($dir);
        if ($names === false) {
            return [];
        }

        return array_values(array_filter($names, static function (string $n): bool {
            return $n !== '.' && $n !== '..';
        }));
    }

    /**
     * Whether a function exists and isn't disabled.
     */
    public static function funcAvailable(string $name): bool
    {
        if (!function_exists($name)) {
            return false;
        }
        $disabled = array_map('trim', explode(',', (string) ini_get('disable_functions')));

        return !in_array($name, $disabled, true);
    }
}

/**
 * Files in the data dir: every one starts with Sgp::GUARD, so even in a
 * public directory nobody can download them.
 */
final class GuardedFile
{
    public static function read(string $file): ?string
    {
        $s = @file_get_contents($file);
        if ($s === false || strncmp($s, Sgp::GUARD, strlen(Sgp::GUARD)) !== 0) {
            return null;
        }

        return substr($s, strlen(Sgp::GUARD));
    }

    public static function write(string $file, string $data): bool
    {
        $tmp = $file . '.' . bin2hex(random_bytes(4)) . '.tmp.php';
        if (@file_put_contents($tmp, Sgp::GUARD . $data) === false || !@rename($tmp, $file)) {
            @unlink($tmp);

            return false;
        }

        return true;
    }

    /**
     * @return array<mixed>
     */
    public static function readJson(string $file): array
    {
        return Json::decodeArray(self::read($file));
    }
}

/**
 * Remembers file hashes by (size, mtime, ctime, inode), so the manifest
 * doesn't rehash unchanged files.
 */
final class HashCache
{
    private Paths $paths;

    /** @var array<mixed> */
    private array $entries;

    /** @var array<string, list<int|string>> */
    private array $seen = [];

    private bool $changed = false;

    public function __construct(Paths $paths)
    {
        $this->paths = $paths;
        $this->entries = GuardedFile::readJson($paths->data . '/hashcache.php');
    }

    /**
     * Returns the sha1 of a file and, if $git is set, also git's blob id
     * (sha1 of "blob <size>\0" + content); null if unreadable. Git ids are
     * only computed when asked, and cached alongside the sha1.
     *
     * @param array<int|string, int> $st
     *
     * @return array{0: string, 1: ?string}|null
     */
    public function hash(string $rel, string $abs, array $st, bool $git = false): ?array
    {
        $key = [$st['size'], $st['mtime'], $st['ctime'], $st['ino']];
        $cached = $this->entries[$rel] ?? null;
        if (is_array($cached) && in_array(count($cached), [5, 6], true) && array_slice($cached, 0, 4) === $key && is_string($cached[4])) {
            $gitHash = isset($cached[5]) && is_string($cached[5]) ? $cached[5] : null;
            if (!$git || $gitHash !== null) {
                $this->seen[$rel] = $gitHash === null ? [...$key, $cached[4]] : [...$key, $cached[4], $gitHash];

                return [$cached[4], $gitHash];
            }
        }
        $hashes = $git ? self::hashBoth($abs, $st['size']) : self::sha1Only($abs);
        if ($hashes === null) {
            return null;
        }
        // Files modified within the last seconds may change again within the
        // same mtime second; don't trust the cache for them.
        if ($st['mtime'] < time() - 2 && $st['ctime'] < time() - 2) {
            $this->seen[$rel] = $hashes[1] === null ? [...$key, $hashes[0]] : [...$key, $hashes[0], $hashes[1]];
            $this->changed = true;
        }

        return $hashes;
    }

    /**
     * @return array{0: string, 1: null}|null
     */
    private static function sha1Only(string $abs): ?array
    {
        $h = @sha1_file($abs);

        return $h === false ? null : [$h, null];
    }

    /**
     * Reads the file once for both hashes.
     *
     * @return array{0: string, 1: string}|null
     */
    private static function hashBoth(string $abs, int $size): ?array
    {
        $fh = @fopen($abs, 'rb');
        if ($fh === false) {
            return null;
        }
        $plain = hash_init('sha1');
        $git = hash_init('sha1');
        hash_update($git, 'blob ' . $size . "\0");
        while (!feof($fh)) {
            $chunk = fread($fh, 1048576);
            if ($chunk === false) {
                fclose($fh);

                return null;
            }
            hash_update($plain, $chunk);
            hash_update($git, $chunk);
        }
        fclose($fh);

        return [hash_final($plain), hash_final($git)];
    }

    /**
     * Merges the entries of this walk; $owns($rel) says which entries this
     * walk was responsible for (others are kept).
     *
     * @param callable(string): bool $owns
     */
    public function save(callable $owns): void
    {
        FileLock::with($this->paths, 'hashcache', function () use ($owns): void {
            $file = $this->paths->data . '/hashcache.php';
            $cur = GuardedFile::readJson($file);
            $before = count($cur);
            foreach (array_keys($cur) as $rel) {
                if (!isset($this->seen[$rel]) && $owns((string) $rel)) {
                    unset($cur[$rel]);
                }
            }
            if (!$this->changed && count($cur) === $before) {
                return;
            }
            foreach ($this->seen as $rel => $v) {
                $cur[$rel] = $v;
            }
            GuardedFile::write($file, Json::encode($cur));
        });
    }
}

/**
 * An error reported to the client with a machine-readable code.
 */
final class HelperError extends \Exception
{
    public string $codeName;

    public function __construct(string $codeName, string $message)
    {
        parent::__construct($message);
        $this->codeName = $codeName;
    }
}

/**
 * The request payload, optionally gzip-decoded.
 */
final class Input implements ByteSource
{
    private ByteSource $src;

    /** @var resource|null an InflateContext on PHP 8 */
    private $inflate;

    private string $buf = '';

    private int $pos = 0;

    private bool $eof = false;

    public function __construct(ByteSource $src, bool $gzip)
    {
        $this->src = $src;
        if ($gzip) {
            $ctx = inflate_init(ZLIB_ENCODING_GZIP);
            if ($ctx === false) {
                throw new HelperError('internal', 'zlib not available');
            }
            $this->inflate = $ctx;
        }
    }

    private function fill(): bool
    {
        if ($this->eof) {
            return false;
        }
        $chunk = $this->src->read(262144);
        if ($this->inflate === null) {
            if ($chunk === '') {
                $this->eof = true;

                return false;
            }
            $data = $chunk;
        } else {
            $data = inflate_add($this->inflate, $chunk, $chunk === '' ? ZLIB_FINISH : ZLIB_SYNC_FLUSH);
            if ($data === false) {
                throw new HelperError('protocol', 'gzip decoding failed');
            }
            if ($chunk === '') {
                $this->eof = true;
            }
        }
        if ($this->pos >= strlen($this->buf)) {
            $this->buf = $data;
        } else {
            $this->buf = substr($this->buf, $this->pos) . $data;
        }
        $this->pos = 0;

        return true;
    }

    public function read(int $n): string
    {
        while (strlen($this->buf) - $this->pos < $n) {
            if (!$this->fill()) {
                break;
            }
        }
        $out = substr($this->buf, $this->pos, $n);
        $this->pos += strlen($out);

        return $out;
    }

    public function readExact(int $n): string
    {
        $out = $this->read($n);
        if (strlen($out) !== $n) {
            throw new HelperError('truncated', 'unexpected end of payload');
        }

        return $out;
    }

    /**
     * Reads and discards the rest of the payload.
     */
    public function drain(): void
    {
        while ($this->fill()) {
            $this->buf = '';
            $this->pos = 0;
        }
    }
}

/**
 * Every write is appended as one JSON line; rotated at MAX_SIZE (one old
 * file is kept).
 */
final class Journal
{
    public const MAX_SIZE = 4194304;

    private Paths $paths;

    private string $user;

    public function __construct(Paths $paths, string $user)
    {
        $this->paths = $paths;
        $this->user = $user;
    }

    /**
     * @param array<string, string> $extra
     */
    public function append(string $op, string $rel, string $old, string $new, array $extra = []): void
    {
        $file = $this->paths->data . '/journal.php';
        $line = Json::encode(array_merge(
            ['t' => time(), 'u' => $this->user, 'op' => $op, 'p' => $rel, 'o' => $old, 'n' => $new],
            $extra
        )) . "\n";
        FileLock::with($this->paths, 'journal', function () use ($file, $line): void {
            clearstatcache(true, $file);
            if (is_file($file) && filesize($file) > self::MAX_SIZE) {
                @rename($file, $this->paths->data . '/journal.1.php');
            }
            $fh = @fopen($file, 'ab');
            if ($fh === false) {
                return;
            }
            $st = fstat($fh);
            if ($st !== false && $st['size'] === 0) {
                fwrite($fh, Sgp::GUARD);
            }
            fwrite($fh, $line);
            fclose($fh);
        });
    }

    /**
     * All entries, oldest first. Each has at least p (path) and t (time).
     *
     * @return list<array<mixed>>
     */
    public function entries(): array
    {
        $out = [];
        foreach (['journal.1.php', 'journal.php'] as $f) {
            $raw = GuardedFile::read($this->paths->data . '/' . $f);
            if ($raw === null) {
                continue;
            }
            foreach (explode("\n", $raw) as $line) {
                $e = json_decode($line, true);
                if (is_array($e) && is_string($e['p'] ?? null) && is_int($e['t'] ?? null)) {
                    $out[] = $e;
                }
            }
        }

        return $out;
    }
}

final class Json
{
    /**
     * @param mixed $v
     */
    public static function encode($v): string
    {
        $s = json_encode($v, JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_INVALID_UTF8_SUBSTITUTE);

        return $s === false ? 'null' : $s;
    }

    /**
     * Decodes a JSON object/array; anything else yields [].
     *
     * @return array<mixed>
     */
    public static function decodeArray(?string $s): array
    {
        if ($s === null) {
            return [];
        }
        $v = json_decode($s, true);

        return is_array($v) ? $v : [];
    }
}

/**
 * Keys: the ones in the helper file plus those added with `sgp key add`
 * (stored guarded in the data dir, so helper updates keep them). Keys in the
 * file win.
 */
final class Keys
{
    /**
     * Keys added to the data dir.
     *
     * @return array<string, string>
     */
    public static function added(string $dataDir): array
    {
        $out = [];
        foreach (GuardedFile::readJson($dataDir . '/keys.php') as $id => $k) {
            if (is_string($k)) {
                $out[(string) $id] = $k;
            }
        }

        return $out;
    }

    /**
     * @return array<string, string>
     */
    public static function all(Config $config): array
    {
        return $config->keys + self::added($config->dataPath());
    }

    /**
     * @param array<string, string> $keys
     */
    public static function write(Paths $paths, array $keys): void
    {
        if (!GuardedFile::write($paths->data . '/keys.php', Json::encode((object) $keys))) {
            throw new HelperError('io', 'cannot write keys');
        }
    }
}

/**
 * PHP syntax check with the server's own parser (no exec needed).
 */
final class Linter
{
    public static function available(): bool
    {
        return function_exists('token_get_all') && defined('TOKEN_PARSE');
    }

    /**
     * Returns null if fine (or if linting is unavailable), else the error.
     */
    public static function check(string $file): ?string
    {
        if (!self::available()) {
            return null;
        }
        $code = @file_get_contents($file);
        if ($code === false) {
            return 'cannot read file for lint';
        }
        try {
            if (token_get_all($code, TOKEN_PARSE) === []) {
                return null; // empty file
            }
        } catch (\ParseError $e) {
            return 'PHP ' . PHP_VERSION . ' syntax error on line ' . $e->getLine() . ': ' . $e->getMessage();
        }

        return null;
    }
}

/**
 * Advisory locks: purely informational, sgp warns and holds back pushes.
 */
final class Locks
{
    /**
     * @return array<string, array{u: string, t: int, m: string}>
     */
    public static function read(Paths $paths): array
    {
        $out = [];
        foreach (GuardedFile::readJson($paths->data . '/locks.php') as $rel => $l) {
            if (!is_array($l) || !is_string($l['u'] ?? null)) {
                continue;
            }
            $t = $l['t'] ?? 0;
            $m = $l['m'] ?? '';
            $out[(string) $rel] = ['u' => $l['u'], 't' => is_int($t) ? $t : 0, 'm' => is_string($m) ? $m : ''];
        }

        return $out;
    }

    /**
     * @param array<string, array{u: string, t: int, m: string}> $locks
     */
    public static function write(Paths $paths, array $locks): void
    {
        GuardedFile::write($paths->data . '/locks.php', Json::encode((object) $locks));
    }
}

/**
 * Decrypts the frames of a request envelope.
 */
final class Opener implements ByteSource
{
    /** @var resource */
    private $in;

    private string $key;

    private string $pre;

    private int $idx = 0;

    private string $buf = '';

    private int $pos = 0;

    public bool $done = false;

    /**
     * @param resource $in
     */
    public function __construct($in, string $secret, string $salt, string $pre, string $info)
    {
        $this->in = $in;
        $this->pre = $pre;
        $this->key = Envelope::key($secret, $salt, $info);
    }

    /**
     * Reads and decrypts the next frame.
     *
     * @return array{0: string, 1: bool} payload and final flag
     */
    public function frame(): array
    {
        if ($this->done) {
            throw new HelperError('protocol', 'read after final frame');
        }
        $u = unpack('N', Envelope::readExact($this->in, 4));
        $v = is_array($u) && is_int($u[1] ?? null) ? $u[1] : 0;
        $final = ($v & 0x80000000) !== 0;
        $len = $v & 0x7fffffff;
        if ($len < 16 || $len > Sgp::MAX_FRAME + 16) {
            throw new HelperError('protocol', 'invalid frame length');
        }
        $ct = Envelope::readExact($this->in, $len);
        $p = openssl_decrypt(
            substr($ct, 0, -16),
            'aes-256-gcm',
            $this->key,
            OPENSSL_RAW_DATA,
            Envelope::nonce($this->idx),
            substr($ct, -16),
            Envelope::aad($this->pre, $this->idx, $final)
        );
        if ($p === false) {
            throw new HelperError('auth', 'frame authentication failed');
        }
        ++$this->idx;
        $this->done = $final;

        return [$p, $final];
    }

    public function read(int $n): string
    {
        while ($this->pos >= strlen($this->buf)) {
            if ($this->done) {
                return '';
            }
            $f = $this->frame();
            $this->buf = $f[0];
            $this->pos = 0;
        }
        $out = substr($this->buf, $this->pos, $n);
        $this->pos += strlen($out);

        return $out;
    }
}

/**
 * One request operation (the "op" of the request header).
 */
interface Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void;
}

/**
 * Typed access to request parameters.
 */
final class Params
{
    /** @var array<mixed> */
    private array $p;

    /**
     * @param array<mixed> $p
     */
    public function __construct(array $p)
    {
        $this->p = $p;
    }

    public function has(string $k): bool
    {
        return isset($this->p[$k]);
    }

    public function str(string $k, string $default = ''): string
    {
        $v = $this->p[$k] ?? null;

        return is_scalar($v) ? (string) $v : $default;
    }

    public function int(string $k, int $default = 0): int
    {
        $v = $this->p[$k] ?? null;

        return is_scalar($v) ? (int) $v : $default;
    }

    public function bool(string $k): bool
    {
        return !empty($this->p[$k]);
    }

    /**
     * A list of strings (a single scalar counts as a list of one).
     *
     * @return list<string>
     */
    public function strings(string $k): array
    {
        $v = $this->p[$k] ?? [];
        $out = [];
        foreach (is_array($v) ? $v : [$v] as $x) {
            if (is_scalar($x)) {
                $out[] = (string) $x;
            }
        }

        return $out;
    }

    /**
     * A list of objects.
     *
     * @return list<self>
     */
    public function items(string $k): array
    {
        $v = $this->p[$k] ?? [];
        $out = [];
        foreach (is_array($v) ? $v : [] as $x) {
            if (is_array($x)) {
                $out[] = new self($x);
            }
        }

        return $out;
    }
}

/**
 * The jail and the helper's own files. All client paths are relative to the
 * root; nothing outside it, the helper itself and the data dir are touched.
 */
final class Paths
{
    public string $root;

    public string $data;

    public string $self;

    /** Prefix of staged helper updates. */
    public string $stage;

    public function __construct(Config $config)
    {
        $root = realpath($config->root === '' ? dirname($config->file) : $config->root);
        if ($root === false) {
            throw new HelperError('config', 'SGP_ROOT does not exist');
        }
        $this->root = $root;
        $data = $config->dataPath();
        if (!is_dir($data) && !@mkdir($data, 0755, true) && !is_dir($data)) {
            throw new HelperError('config', 'cannot create data dir');
        }
        $this->data = (string) realpath($data);
        $self = realpath($config->file);
        $this->self = $self === false ? $config->file : $self;
        $this->stage = substr($this->self, 0, -4) . '.new-';
        $this->protectDataDir();
    }

    private function protectDataDir(): void
    {
        if (!file_exists($this->data . '/index.php')) {
            @file_put_contents($this->data . '/index.php', Sgp::GUARD);
        }
        if (!file_exists($this->data . '/.htaccess')) {
            @file_put_contents(
                $this->data . '/.htaccess',
                "<IfModule mod_authz_core.c>\nRequire all denied\n</IfModule>\n<IfModule !mod_authz_core.c>\nDeny from all\n</IfModule>\n"
            );
        }
    }

    /**
     * Validates a root-relative path. '' is the root itself.
     *
     * @param mixed $rel
     */
    public function check($rel): void
    {
        if (!is_string($rel) || strpos($rel, "\0") !== false || strpos($rel, '\\') !== false) {
            throw new HelperError('path', 'invalid path');
        }
        if ($rel === '') {
            return;
        }
        if ($rel[0] === '/' || substr($rel, -1) === '/') {
            throw new HelperError('path', 'invalid path: ' . $rel);
        }
        foreach (explode('/', $rel) as $part) {
            if (in_array($part, ['', '.', '..'], true)) {
                throw new HelperError('path', 'invalid path: ' . $rel);
            }
        }
    }

    public function abs(string $rel): string
    {
        return $rel === '' ? $this->root : $this->root . '/' . $rel;
    }

    /**
     * Reports whether an absolute path is the helper itself or lies in the data dir.
     */
    public function isReserved(string $abs): bool
    {
        if ($abs === $this->data || strpos($abs, $this->data . '/') === 0) {
            return true;
        }

        return $abs === $this->self || $abs === $this->self . '.bak' || strpos($abs, $this->stage) === 0;
    }

    /**
     * Validates $rel for writing and returns its absolute path. Parents must
     * not be symlinks. The target itself may be one: it is replaced or
     * removed (rename/unlink act on the link), never written through.
     */
    public function safe(string $rel): string
    {
        $this->check($rel);
        if ($rel === '') {
            throw new HelperError('path', 'cannot write the root');
        }
        $abs = $this->abs($rel);
        if ($this->isReserved($abs)) {
            throw new HelperError('path', 'reserved path: ' . $rel);
        }
        $cur = $this->root;
        $parts = explode('/', $rel);
        array_pop($parts);
        foreach ($parts as $part) {
            $cur .= '/' . $part;
            if (is_link($cur)) {
                throw new HelperError('path', 'path contains a symlink: ' . $rel);
            }
            if (!file_exists($cur)) {
                break;
            }
        }

        return $abs;
    }

    /**
     * Creates the directory $rel and its parents.
     */
    public function mkdirs(string $rel): void
    {
        if ($rel === '' || $rel === '.') {
            return;
        }
        $cur = $this->root;
        foreach (explode('/', $rel) as $part) {
            $cur .= '/' . $part;
            if (is_link($cur)) {
                throw new HelperError('path', 'path contains a symlink');
            }
            if (is_dir($cur)) {
                continue;
            }
            if (file_exists($cur)) {
                throw new HelperError('conflict', 'not a directory: ' . substr($cur, strlen($this->root) + 1));
            }
            if (!@mkdir($cur, 0777) && !is_dir($cur)) {
                throw new HelperError('io', 'cannot create directory');
            }
        }
    }

    /**
     * Creates the parent directories of $rel.
     */
    public function mkdirParents(string $rel): void
    {
        $dir = dirname($rel);
        $this->mkdirs($dir === '.' ? '' : $dir);
    }
}

/**
 * Writes the files of a tar stream. Each entry carries PAX records:
 * SGP.expect (compare-and-swap: '-' absent, '*' any, or a hash), SGP.sha1
 * (verified after upload) and optionally SGP.lint. Symlink entries create
 * links. Results are reported per path.
 */
final class PutOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $results = [];
        while (($e = Tar::next($in)) !== null) {
            $rel = $e['name'];
            $size = $e['size'];
            $expect = $e['pax']['SGP.expect'] ?? '';
            $want = $e['pax']['SGP.sha1'] ?? '';
            if ($e['type'] === '2') {
                Tar::skip($in, $size);
                $results[] = $c->store->putLink($rel, $e['link'], $expect, $want);
                continue;
            }
            if ($e['type'] !== '0' && $e['type'] !== "\0") {
                Tar::skip($in, $size);
                continue;
            }
            try {
                if ($expect === '' || $want === '') {
                    throw new HelperError('protocol', 'missing SGP.expect or SGP.sha1');
                }
                $abs = $c->paths->safe($rel);
                $c->paths->mkdirParents($rel);
                [$tmp, $fh] = Fs::tmpFor($abs);
            } catch (HelperError $err) {
                Tar::skip($in, $size);
                $results[] = Store::failure($rel, $err);
                continue;
            }
            $results[] = $this->receive($c, $in, $e['pax'], $rel, $abs, $tmp, $fh, $size, $expect, $want);
        }
        $in->drain();
        $out->header(['ok' => true, 'results' => $results]);
        $out->close();
    }

    /**
     * @param array<string, string> $pax
     * @param resource              $fh
     *
     * @return array<string, mixed>
     */
    private function receive(Context $c, Input $in, array $pax, string $rel, string $abs, string $tmp, $fh, int $size, string $expect, string $want): array
    {
        $ctx = hash_init('sha1');
        $left = $size;
        $writeOk = true;
        while ($left > 0) {
            $chunk = $in->read(min($left, 1048576));
            if ($chunk === '') {
                fclose($fh);
                @unlink($tmp);
                throw new HelperError('truncated', 'truncated tar data');
            }
            hash_update($ctx, $chunk);
            if ($writeOk && fwrite($fh, $chunk) !== strlen($chunk)) {
                $writeOk = false;
            }
            $left -= strlen($chunk);
        }
        fclose($fh);
        $in->readExact(strlen(Tar::pad($size)));
        $got = hash_final($ctx);
        if (!$writeOk) {
            @unlink($tmp);

            return ['path' => $rel, 'status' => 'error', 'code' => 'io', 'error' => 'write failed (disk full?)'];
        }
        if ($got !== $want) {
            @unlink($tmp);

            return ['path' => $rel, 'status' => 'error', 'code' => 'integrity', 'error' => 'hash mismatch after upload'];
        }
        if (!empty($pax['SGP.lint']) && ($lint = Linter::check($tmp)) !== null) {
            @unlink($tmp);

            return ['path' => $rel, 'status' => 'lint', 'code' => 'lint', 'error' => $lint];
        }
        try {
            $r = $c->store->commit($rel, $abs, $tmp, $expect, $got);
        } catch (HelperError $err) {
            @unlink($tmp);

            return array_merge(Store::failure($rel, $err), ['status' => 'error']);
        }
        $r['path'] = $rel;
        $r['hash'] = $got;

        return $r;
    }
}

/**
 * Streams one file from an offset (resumable downloads).
 */
final class ReadOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $rel = $p->str('path');
        $offset = max(0, $p->int('offset'));
        $c->paths->check($rel);
        $abs = $c->paths->abs($rel);
        $st = @lstat($abs);
        if ($rel === '' || $c->paths->isReserved($abs) || $st === false || Fs::statType($st) !== 'f') {
            throw new HelperError('missing', 'no such file');
        }
        $fh = @fopen($abs, 'rb');
        if ($fh === false) {
            throw new HelperError('io', 'cannot open file');
        }
        $st = fstat($fh);
        if ($st === false || $offset > $st['size']) {
            fclose($fh);
            throw new HelperError('offset', 'offset beyond end of file');
        }
        fseek($fh, $offset);
        $out->header(['ok' => true, 'size' => $st['size'], 'mtime' => $st['mtime']]);
        while (!feof($fh)) {
            $chunk = fread($fh, 1048576);
            if ($chunk === false || $chunk === '') {
                break;
            }
            $out->write($chunk);
        }
        fclose($fh);
        $out->close();
    }
}

/**
 * Rejects requests outside the clock window and salts seen before.
 */
final class ReplayGuard
{
    public static function check(Paths $paths, string $salt, int $time): void
    {
        if (abs(time() - $time) > Sgp::CLOCK_SKEW) {
            throw new HelperError('clock', 'request time outside of allowed window (server time ' . time() . ')');
        }
        FileLock::with($paths, 'salts', static function () use ($paths, $salt): void {
            $file = $paths->data . '/salts.php';
            $salts = GuardedFile::readJson($file);
            $now = time();
            foreach ($salts as $s => $t) {
                if (!is_int($t) || $t < $now - 2 * Sgp::CLOCK_SKEW) {
                    unset($salts[$s]);
                }
            }
            $hex = bin2hex($salt);
            if (isset($salts[$hex])) {
                throw new HelperError('replay', 'replayed request');
            }
            $salts[$hex] = $now;
            GuardedFile::write($file, Json::encode($salts));
        });
    }
}

/**
 * Encrypts the response envelope: a JSON header frame, then the body.
 */
final class Sealer
{
    /** @var resource */
    private $out;

    private string $key;

    private string $pre;

    private int $idx = 0;

    private string $buf = '';

    /** @var resource|null a DeflateContext on PHP 8 */
    private $deflate;

    /** Whether the header was sent (an error can no longer be reported cleanly). */
    public bool $started = false;

    /**
     * @param resource $out
     */
    public function __construct($out, string $secret, string $salt, string $pre, string $info)
    {
        $this->out = $out;
        $this->pre = $pre;
        $this->key = Envelope::key($secret, $salt, $info);
        fwrite($this->out, $pre);
    }

    public function frame(string $p, bool $final): void
    {
        $tag = '';
        $c = openssl_encrypt(
            $p,
            'aes-256-gcm',
            $this->key,
            OPENSSL_RAW_DATA,
            Envelope::nonce($this->idx),
            $tag,
            Envelope::aad($this->pre, $this->idx, $final),
            16
        );
        if ($c === false) {
            throw new HelperError('internal', 'encryption failed');
        }
        $len = strlen($c) + 16;
        if ($final) {
            $len |= 0x80000000;
        }
        fwrite($this->out, pack('N', $len) . $c . $tag);
        fflush($this->out);
        flush();
        ++$this->idx;
    }

    /**
     * @param array<string, mixed> $data
     */
    public function header(array $data): void
    {
        $this->started = true;
        $this->frame(Json::encode($data), false);
    }

    public function gzip(int $level): void
    {
        $ctx = deflate_init(ZLIB_ENCODING_GZIP, ['level' => $level]);
        if ($ctx === false) {
            throw new HelperError('internal', 'zlib not available');
        }
        $this->deflate = $ctx;
    }

    public function write(string $data): void
    {
        if ($this->deflate !== null) {
            $data = (string) deflate_add($this->deflate, $data, ZLIB_NO_FLUSH);
        }
        $this->buf .= $data;
        $this->flushFull();
    }

    public function close(): void
    {
        if ($this->deflate !== null) {
            $this->buf .= (string) deflate_add($this->deflate, '', ZLIB_FINISH);
            $this->deflate = null;
            $this->flushFull();
        }
        $this->frame($this->buf, true);
        $this->buf = '';
    }

    private function flushFull(): void
    {
        while (strlen($this->buf) > Sgp::MAX_FRAME) {
            $this->frame(substr($this->buf, 0, Sgp::MAX_FRAME), false);
            $this->buf = substr($this->buf, Sgp::MAX_FRAME);
        }
    }
}

/**
 * Replaces this helper: stage a new file next to it (the client tests it over
 * HTTP), then commit (backup + rename) or abort. Versioned separately from
 * the helper (Sgp::UPDATE_PROTOCOLS), so any sgp speaking a shared update
 * protocol can replace any helper.
 */
final class SelfUpdateOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $proto = $p->int('update_protocol');
        if (!in_array($proto, Sgp::UPDATE_PROTOCOLS, true)) {
            throw new HelperError('version', 'helper update protocol ' . $proto . ' is not supported by the helper '
                . Sgp::VERSION . ' (it speaks ' . implode(', ', Sgp::UPDATE_PROTOCOLS) . ')');
        }
        $action = $p->str('action');
        // Refuse downgrades (an older sgp replacing a newer helper), unless asked.
        $client = $p->str('version');
        if ($action === 'stage' && !$p->bool('downgrade') && ($client === '' || version_compare($client, Sgp::VERSION, '<'))) {
            throw new HelperError('version', 'sgp ' . ($client === '' ? '(unknown)' : $client) . ' is older than the helper '
                . Sgp::VERSION . ' on the server: update sgp instead (or force a downgrade)');
        }
        $paths = $c->paths;
        $dir = dirname($paths->self);
        $prefix = basename($paths->stage);
        foreach (Fs::names($dir) as $n) {
            if (strpos($n, $prefix) === 0 && @filemtime($dir . '/' . $n) < time() - 3600) {
                @unlink($dir . '/' . $n);
            }
        }
        if ($action === 'stage') {
            $this->stage($c, $p, $in, $out, $dir, $prefix);

            return;
        }
        $name = $p->str('name');
        if (preg_match('/^' . preg_quote($prefix, '/') . '[a-f0-9]{12}\.php$/', $name) !== 1 || !is_file($dir . '/' . $name)) {
            throw new HelperError('missing', 'no such staged helper');
        }
        if ($action === 'abort') {
            @unlink($dir . '/' . $name);
        } elseif ($action === 'commit') {
            $this->commit($c, $dir . '/' . $name);
        } else {
            throw new HelperError('protocol', 'unknown action');
        }
        $out->header(['ok' => true]);
        $out->close();
    }

    private function stage(Context $c, Params $p, Input $in, Sealer $out, string $dir, string $prefix): void
    {
        $src = '';
        while (($chunk = $in->read(1048576)) !== '') {
            $src .= $chunk;
        }
        if (sha1($src) !== $p->str('sha1') || strpos($src, '<?php') !== 0) {
            throw new HelperError('integrity', 'invalid helper source');
        }
        $name = $prefix . bin2hex(random_bytes(6)) . '.php';
        if (@file_put_contents($dir . '/' . $name, $src) !== strlen($src)) {
            throw new HelperError('io', 'cannot write staged helper');
        }
        $perms = fileperms($c->paths->self);
        if ($perms !== false) {
            @chmod($dir . '/' . $name, $perms & 0777);
        }
        $out->header(['ok' => true, 'name' => $name]);
        $out->close();
    }

    private function commit(Context $c, string $staged): void
    {
        $self = $c->paths->self;
        // Keys in this helper file that the new one may not contain (it was
        // rendered by one user, with only their key) move to the data dir, so
        // nobody loses access. A key id in the new file wins over these.
        $added = Keys::added($c->paths->data);
        $merged = $added + $c->config->keys;
        if ($merged !== $added) {
            Keys::write($c->paths, $merged);
        }
        if (!@copy($self, $self . '.bak')) {
            throw new HelperError('io', 'cannot back up the current helper');
        }
        if (!@rename($staged, $self)) {
            throw new HelperError('io', 'cannot replace the helper');
        }
        if (function_exists('opcache_invalidate')) {
            @opcache_invalidate($self, true);
        }
        $c->journal->append('helper-update', basename($self), '', '');
    }
}

/**
 * Constants of this helper release.
 */
final class Sgp
{
    /** Must equal helper.Version in the Go code: sgp and the helper are released together. */
    public const VERSION = '0.6.0';

    public const PROTOCOL = 1;

    /**
     * Versions of the self_update op this helper accepts. They only change when
     * updating itself changes, so a helper can be replaced by any sgp that speaks
     * one of them, whatever the helper version. The info op never changes.
     */
    public const UPDATE_PROTOCOLS = [1];

    public const MAX_FRAME = 1048576;

    /** Every file in the data dir starts with this, so it can't be downloaded. */
    public const GUARD = "<?php exit; ?>\n";

    public const CLOCK_SKEW = 300;

    public const TRASH_DAYS = 30;

    public const TRASH_ID = '/^[0-9]{8}-[0-9]{6}-[a-f0-9]{6}$/';
}

/**
 * Replaces files with compare-and-swap under the commit lock.
 */
final class Store
{
    private Paths $paths;

    private Trash $trash;

    private Journal $journal;

    public function __construct(Paths $paths, Trash $trash, Journal $journal)
    {
        $this->paths = $paths;
        $this->trash = $trash;
        $this->journal = $journal;
    }

    /**
     * Atomically replaces $rel with $tmp (a file or a symlink) if the current
     * content matches $expect ('-' = absent, '*' = any file or link, else a
     * hash). Modes are only carried over between files: chmod would follow a
     * symlink.
     *
     * @return array<string, mixed> result for the client
     */
    public function commit(string $rel, string $abs, string $tmp, string $expect, string $newHash): array
    {
        $extra = [];
        $lock = new FileLock($this->paths, 'commit');
        try {
            $cur = Fs::current($abs);
            $ok = $expect === '*' ? ($cur !== 'dir' && $cur !== 'other') : $cur === $expect;
            if (!$ok) {
                @unlink($tmp);

                return ['status' => 'conflict', 'current' => $cur];
            }
            if ($cur !== '-') {
                $this->trash->store($abs, $rel);
                if (is_link($abs)) {
                    $extra['ok'] = (string) @readlink($abs);
                } elseif (!is_link($tmp)) {
                    $perms = fileperms($abs);
                    if ($perms !== false) {
                        @chmod($tmp, $perms & 0777);
                    }
                }
            }
            if (!@rename($tmp, $abs)) {
                @unlink($tmp);
                throw new HelperError('io', 'cannot rename into place');
            }
        } finally {
            $lock->release();
        }
        clearstatcache(true, $abs);
        $st = lstat($abs);
        if ($st === false) {
            throw new HelperError('io', 'file vanished after writing');
        }
        if (Fs::statType($st) === 'l') {
            $extra['nk'] = (string) @readlink($abs);
        }
        $this->journal->append('put', $rel, $cur, $newHash, $extra);

        return ['status' => 'ok', 'size' => $st['size'], 'mtime' => $st['mtime'], 'mode' => sprintf('%04o', $st['mode'] & 0777)];
    }

    /**
     * Creates or replaces $rel with a symlink to $target.
     *
     * @return array<string, mixed>
     */
    public function putLink(string $rel, string $target, string $expect, string $want): array
    {
        try {
            if ($expect === '' || $want === '') {
                throw new HelperError('protocol', 'missing SGP.expect or SGP.sha1');
            }
            if ($target === '' || strpos($target, "\0") !== false) {
                throw new HelperError('protocol', 'invalid symlink target');
            }
            if (Fs::linkHash($target) !== $want) {
                throw new HelperError('integrity', 'hash mismatch after upload');
            }
            $abs = $this->paths->safe($rel);
            $this->paths->mkdirParents($rel);
            $tmp = Fs::tmpLink($abs, $target);
            $r = $this->commit($rel, $abs, $tmp, $expect, $want);
            $r['path'] = $rel;
            $r['hash'] = $want;

            return $r;
        } catch (HelperError $err) {
            return self::failure($rel, $err);
        }
    }

    /**
     * A per-path error result.
     *
     * @return array<string, mixed>
     */
    public static function failure(string $rel, HelperError $err): array
    {
        return [
            'path' => $rel,
            'status' => $err->codeName === 'conflict' ? 'conflict' : 'error',
            'code' => $err->codeName,
            'error' => $err->getMessage(),
        ];
    }
}

/**
 * Minimal ustar/PAX writer and reader for the file transfers.
 */
final class Tar
{
    private const MAX_OCTAL_SIZE = 8589934592;

    public static function octal(int $n, int $width): string
    {
        return str_pad(decoct($n), $width - 1, '0', STR_PAD_LEFT) . "\0";
    }

    public static function block(string $name, int $size, int $mode, int $mtime, string $type, string $link = ''): string
    {
        $h = str_pad(substr($name, 0, 100), 100, "\0")
            . self::octal($mode, 8) . self::octal(0, 8) . self::octal(0, 8)
            . self::octal($size, 12) . self::octal($mtime, 12)
            . '        ' . $type . str_pad(substr($link, 0, 100), 100, "\0")
            . "ustar\0" . '00' . str_repeat("\0", 32 + 32 + 8 + 8 + 155 + 12);
        $bytes = unpack('C*', $h);
        $sum = is_array($bytes) ? array_sum($bytes) : 0;

        return substr_replace($h, str_pad(decoct((int) $sum), 6, '0', STR_PAD_LEFT) . "\0 ", 148, 8);
    }

    public static function paxRecord(string $key, string $value): string
    {
        $body = ' ' . $key . '=' . $value . "\n";
        $len = strlen($body) + 1;
        while (strlen((string) $len) + strlen($body) !== $len) {
            $len = strlen((string) $len) + strlen($body);
        }

        return $len . $body;
    }

    /**
     * Header for a regular file, with PAX records for long names and huge sizes.
     */
    public static function header(string $name, int $size, int $mode, int $mtime): string
    {
        $out = '';
        $pax = '';
        if (strlen($name) > 100) {
            $pax .= self::paxRecord('path', $name);
        }
        if ($size >= self::MAX_OCTAL_SIZE) {
            $pax .= self::paxRecord('size', (string) $size);
        }
        if ($pax !== '') {
            $out .= self::block('PaxHeader', strlen($pax), 0644, $mtime, 'x');
            $out .= $pax . self::pad(strlen($pax));
        }

        return $out . self::block($name, $size >= self::MAX_OCTAL_SIZE ? 0 : $size, $mode, $mtime, '0');
    }

    public static function pad(int $size): string
    {
        $r = $size % 512;

        return $r === 0 ? '' : str_repeat("\0", 512 - $r);
    }

    /**
     * Reads the next entry header. Returns null at the end.
     *
     * @return array{name: string, size: int, mode: int, type: string, link: string, pax: array<string, string>}|null
     */
    public static function next(Input $in): ?array
    {
        $pax = [];
        while (true) {
            $h = $in->read(512);
            if ($h === '') {
                return null;
            }
            if (strlen($h) !== 512) {
                throw new HelperError('protocol', 'truncated tar header');
            }
            if ($h === str_repeat("\0", 512)) {
                return null;
            }
            $name = rtrim(substr($h, 0, 100), "\0");
            $prefix = rtrim(substr($h, 345, 155), "\0");
            if ($prefix !== '' && substr($h, 257, 5) === 'ustar') {
                $name = $prefix . '/' . $name;
            }
            $size = (int) octdec(trim(substr($h, 124, 12), " \0"));
            $mode = (int) octdec(trim(substr($h, 100, 8), " \0"));
            $type = $h[156];
            $link = rtrim(substr($h, 157, 100), "\0");
            if ($type === 'x' || $type === 'g') {
                $data = $in->readExact($size);
                $in->readExact(strlen(self::pad($size)));
                if ($type === 'x') {
                    $pax = self::parsePax($data);
                }
                continue;
            }
            if (isset($pax['path'])) {
                $name = $pax['path'];
            }
            if (isset($pax['size'])) {
                $size = (int) $pax['size'];
            }
            if (isset($pax['linkpath'])) {
                $link = $pax['linkpath'];
            }

            return ['name' => $name, 'size' => $size, 'mode' => $mode, 'type' => $type, 'link' => $link, 'pax' => $pax];
        }
    }

    /**
     * @return array<string, string>
     */
    private static function parsePax(string $data): array
    {
        $pax = [];
        $pos = 0;
        while ($pos < strlen($data)) {
            $sp = strpos($data, ' ', $pos);
            if ($sp === false) {
                break;
            }
            $len = (int) substr($data, $pos, $sp - $pos);
            if ($len <= 0) {
                break;
            }
            $rec = substr($data, $sp + 1, $len - ($sp - $pos) - 2);
            $eq = strpos($rec, '=');
            if ($eq !== false) {
                $pax[substr($rec, 0, $eq)] = substr($rec, $eq + 1);
            }
            $pos += $len;
        }

        return $pax;
    }

    /**
     * Skips an entry's data and padding.
     */
    public static function skip(Input $in, int $size): void
    {
        $left = $size + strlen(self::pad($size));
        while ($left > 0) {
            $c = $in->read(min($left, 1048576));
            if ($c === '') {
                throw new HelperError('truncated', 'truncated tar data');
            }
            $left -= strlen($c);
        }
    }
}

/**
 * Old versions of replaced or deleted files, kept for Sgp::TRASH_DAYS days.
 * One trash dir per request.
 */
final class Trash
{
    private Paths $paths;

    private ?string $dir = null;

    public function __construct(Paths $paths)
    {
        $this->paths = $paths;
    }

    /**
     * Copies the file at $abs into the trash. Symlinks are not copied (that
     * would read through them); the journal records their target instead.
     */
    public function store(string $abs, string $rel): void
    {
        if (is_link($abs)) {
            return;
        }
        if ($this->dir === null) {
            $this->prune();
            $this->dir = $this->paths->data . '/trash/' . gmdate('Ymd-His') . '-' . bin2hex(random_bytes(3));
        }
        $target = $this->dir . '/' . $rel . '.php';
        if (!is_dir(dirname($target)) && !@mkdir(dirname($target), 0755, true) && !is_dir(dirname($target))) {
            throw new HelperError('io', 'cannot create trash dir');
        }
        $src = @fopen($abs, 'rb');
        $dst = @fopen($target, 'wb');
        if ($src === false || $dst === false) {
            throw new HelperError('io', 'cannot copy to trash');
        }
        fwrite($dst, Sgp::GUARD);
        stream_copy_to_stream($src, $dst);
        fclose($src);
        fclose($dst);
    }

    /**
     * Removes trash older than Sgp::TRASH_DAYS, at most once per hour.
     */
    private function prune(): void
    {
        $base = $this->paths->data . '/trash';
        $marker = $this->paths->data . '/trash-pruned.php';
        if (!is_dir($base) || (is_file($marker) && filemtime($marker) > time() - 3600)) {
            return;
        }
        @file_put_contents($marker, Sgp::GUARD);
        $limit = gmdate('Ymd-His', time() - Sgp::TRASH_DAYS * 86400);
        foreach (Fs::names($base) as $n) {
            if (preg_match(Sgp::TRASH_ID, $n) === 1 && substr($n, 0, 15) < $limit) {
                Fs::rmtree($base . '/' . $n);
            }
        }
    }
}

/**
 * Streams one trash entry.
 */
final class TrashGetOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $id = $p->str('id');
        $rel = $p->str('path');
        if (preg_match(Sgp::TRASH_ID, $id) !== 1) {
            throw new HelperError('protocol', 'invalid trash id');
        }
        $c->paths->check($rel);
        $fh = @fopen($c->paths->data . '/trash/' . $id . '/' . $rel . '.php', 'rb');
        if ($fh === false || fread($fh, strlen(Sgp::GUARD)) !== Sgp::GUARD) {
            throw new HelperError('missing', 'no such trash entry');
        }
        $out->header(['ok' => true]);
        while (!feof($fh)) {
            $chunk = fread($fh, 1048576);
            if ($chunk === false || $chunk === '') {
                break;
            }
            $out->write($chunk);
        }
        fclose($fh);
        $out->close();
    }
}

/**
 * Lists trash entries under `prefix` as JSON lines: id, p (path), s (size).
 */
final class TrashListOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $prefix = $p->str('prefix');
        $c->paths->check($prefix);
        $base = $c->paths->data . '/trash';
        $glen = strlen(Sgp::GUARD);
        $out->header(['ok' => true]);
        foreach (Fs::names($base) as $id) {
            if (preg_match(Sgp::TRASH_ID, $id) !== 1) {
                continue;
            }
            $stack = [''];
            while ($stack !== []) {
                $sub = array_pop($stack);
                $dir = $base . '/' . $id . ($sub === '' ? '' : '/' . $sub);
                foreach (Fs::names($dir) as $n) {
                    $rel = $sub === '' ? $n : $sub . '/' . $n;
                    if (is_dir($dir . '/' . $n)) {
                        $stack[] = $rel;
                        continue;
                    }
                    if (substr($rel, -4) !== '.php') {
                        continue;
                    }
                    $rel = substr($rel, 0, -4);
                    if ($prefix !== '' && $rel !== $prefix && strpos($rel, $prefix . '/') !== 0) {
                        continue;
                    }
                    $size = max(0, (int) filesize($dir . '/' . $n) - $glen);
                    $out->write(Json::encode(['id' => $id, 'p' => $rel, 's' => $size]) . "\n");
                }
            }
        }
        $out->close();
    }
}

/**
 * Chunked upload of one large file: chunks are appended to a guarded file
 * in the data dir at the given offset; the final chunk verifies the sha1 and
 * commits with compare-and-swap. Interrupted uploads resume from the offset
 * the helper reports.
 */
final class UploadOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $paths = $c->paths;
        $id = $p->str('id');
        if (preg_match('/^[a-f0-9]{16,64}$/', $id) !== 1) {
            throw new HelperError('protocol', 'invalid upload id');
        }
        $rel = $p->str('path');
        $abs = $paths->safe($rel);
        $offset = $p->int('offset');
        $dir = $paths->data . '/chunks';
        if (!is_dir($dir) && !@mkdir($dir, 0755, true) && !is_dir($dir)) {
            throw new HelperError('io', 'cannot create chunk dir');
        }
        // Clean up stale uploads.
        foreach (Fs::names($dir) as $n) {
            $f = $dir . '/' . $n;
            if (substr($n, -4) === '.php' && @filemtime($f) < time() - 86400) {
                @unlink($f);
            }
        }
        $file = $dir . '/' . $id . '.php';
        $glen = strlen(Sgp::GUARD);
        clearstatcache(true, $file);
        $have = is_file($file) ? (int) filesize($file) - $glen : 0;
        if ($offset === 0 && $have !== 0) {
            @unlink($file);
            $have = 0;
        }
        if ($offset !== $have) {
            $in->drain();
            $out->header(['ok' => false, 'code' => 'offset', 'error' => 'offset mismatch', 'offset' => $have]);
            $out->close();

            return;
        }
        $fh = fopen($file, $offset === 0 ? 'wb' : 'ab');
        if ($fh === false) {
            throw new HelperError('io', 'cannot open chunk file');
        }
        if ($offset === 0) {
            fwrite($fh, Sgp::GUARD);
        }
        while (($chunk = $in->read(1048576)) !== '') {
            if (fwrite($fh, $chunk) !== strlen($chunk)) {
                fclose($fh);
                throw new HelperError('io', 'write failed (disk full?)');
            }
        }
        fclose($fh);
        clearstatcache(true, $file);
        $have = (int) filesize($file) - $glen;
        if (!$p->bool('final')) {
            $out->header(['ok' => true, 'offset' => $have]);
            $out->close();

            return;
        }
        $want = $p->str('sha1');
        $expect = $p->str('expect');
        if ($want === '' || $expect === '') {
            throw new HelperError('protocol', 'missing sha1 or expect');
        }
        $paths->mkdirParents($rel);
        [$tmp, $dst] = Fs::tmpFor($abs);
        $got = $this->copyOut($file, $glen, $tmp, $dst);
        @unlink($file);
        if ($got !== $want) {
            @unlink($tmp);
            throw new HelperError('integrity', 'hash mismatch after upload');
        }
        if ($p->bool('lint') && ($lint = Linter::check($tmp)) !== null) {
            @unlink($tmp);
            $out->header(['ok' => true, 'result' => ['path' => $rel, 'status' => 'lint', 'code' => 'lint', 'error' => $lint]]);
            $out->close();

            return;
        }
        $r = $c->store->commit($rel, $abs, $tmp, $expect, $got);
        $r['path'] = $rel;
        $r['hash'] = $got;
        $out->header(['ok' => true, 'result' => $r]);
        $out->close();
    }

    /**
     * Copies the collected chunks (after the guard) to the temp file and
     * returns their sha1.
     *
     * @param resource $dst
     */
    private function copyOut(string $file, int $glen, string $tmp, $dst): string
    {
        $src = fopen($file, 'rb');
        if ($src === false) {
            fclose($dst);
            @unlink($tmp);
            throw new HelperError('io', 'cannot read chunk file');
        }
        $ctx = hash_init('sha1');
        fseek($src, $glen);
        while (!feof($src)) {
            $chunk = fread($src, 1048576);
            if ($chunk === false || $chunk === '') {
                break;
            }
            hash_update($ctx, $chunk);
            if (fwrite($dst, $chunk) !== strlen($chunk)) {
                fclose($src);
                fclose($dst);
                @unlink($tmp);
                throw new HelperError('io', 'write failed (disk full?)');
            }
        }
        fclose($src);
        fclose($dst);

        return hash_final($ctx);
    }
}

/**
 * Deletes files and symlinks (compare-and-swap, files go to the trash) and
 * empty directories. Results are reported per path.
 */
final class DeleteOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $results = [];
        foreach ($p->items('items') as $item) {
            $rel = $item->str('path');
            try {
                $abs = $c->paths->safe($rel);
                $results[] = $item->str('type') === 'd'
                    ? $this->rmdir($c, $rel, $abs)
                    : $this->delete($c, $rel, $abs, $item->str('expect'));
            } catch (HelperError $err) {
                $results[] = ['path' => $rel, 'status' => 'error', 'code' => $err->codeName, 'error' => $err->getMessage()];
            }
        }
        $out->header(['ok' => true, 'results' => $results]);
        $out->close();
    }

    /**
     * @return array<string, mixed>
     */
    private function rmdir(Context $c, string $rel, string $abs): array
    {
        clearstatcache(true, $abs);
        if (!file_exists($abs) && !is_link($abs)) {
            return ['path' => $rel, 'status' => 'missing'];
        }
        if (!is_dir($abs) || is_link($abs)) {
            return ['path' => $rel, 'status' => 'conflict', 'current' => 'other'];
        }
        if (Fs::names($abs) !== []) {
            return ['path' => $rel, 'status' => 'not-empty'];
        }
        if (!@rmdir($abs)) {
            throw new HelperError('io', 'cannot remove directory');
        }
        $c->journal->append('rmdir', $rel, 'dir', '-');

        return ['path' => $rel, 'status' => 'ok'];
    }

    /**
     * @return array<string, mixed>
     */
    private function delete(Context $c, string $rel, string $abs, string $expect): array
    {
        if ($expect === '') {
            throw new HelperError('protocol', 'missing expect');
        }
        $extra = [];
        $lock = new FileLock($c->paths, 'commit');
        try {
            $cur = Fs::current($abs);
            if ($cur === '-') {
                return ['path' => $rel, 'status' => 'missing'];
            }
            if ($cur === 'dir' || $cur === 'other' || ($expect !== '*' && $cur !== $expect)) {
                return ['path' => $rel, 'status' => 'conflict', 'current' => $cur];
            }
            if (is_link($abs)) {
                $extra['ok'] = (string) @readlink($abs);
            }
            $c->trash->store($abs, $rel);
            if (!@unlink($abs)) {
                throw new HelperError('io', 'cannot delete file');
            }
        } finally {
            $lock->release();
        }
        $c->journal->append('delete', $rel, $cur, '-', $extra);

        return ['path' => $rel, 'status' => 'ok'];
    }
}

/**
 * Consumes the payload and sends back `back` random bytes (used by sgp probe).
 */
final class EchoOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $ctx = hash_init('sha1');
        $n = 0;
        while (($chunk = $in->read(1048576)) !== '') {
            hash_update($ctx, $chunk);
            $n += strlen($chunk);
        }
        $back = min(max(0, $p->int('back')), 268435456);
        $out->header(['ok' => true, 'received' => $n, 'sha1' => hash_final($ctx)]);
        $chunk = random_bytes(65536);
        while ($back > 0) {
            $k = min($back, 65536);
            $out->write($k === 65536 ? $chunk : substr($chunk, 0, $k));
            $back -= $k;
        }
        $out->close();
    }
}

/**
 * Streams regular files as a tar archive. Missing paths and non-files are
 * left out; the client notices.
 */
final class GetOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $paths = $c->paths;
        $list = $p->strings('paths');
        foreach ($list as $rel) {
            $paths->check($rel);
        }
        $out->header(['ok' => true]);
        if ($p->bool('gzip')) {
            $out->gzip(2);
        }
        foreach ($list as $rel) {
            $abs = $paths->abs($rel);
            if ($rel === '' || $paths->isReserved($abs)) {
                continue;
            }
            $st = @lstat($abs);
            if ($st === false || Fs::statType($st) !== 'f') {
                continue;
            }
            $fh = @fopen($abs, 'rb');
            if ($fh === false) {
                continue;
            }
            $st = fstat($fh);
            if ($st === false) {
                fclose($fh);
                continue;
            }
            $size = $st['size'];
            $out->write(Tar::header($rel, $size, $st['mode'] & 0777, $st['mtime']));
            $left = $size;
            while ($left > 0) {
                $chunk = fread($fh, min($left, 1048576));
                if ($chunk === false || $chunk === '') {
                    break;
                }
                $out->write($chunk);
                $left -= strlen($chunk);
            }
            // File shrank while reading: pad, the client detects the hash mismatch.
            while ($left > 0) {
                $n = min($left, 1048576);
                $out->write(str_repeat("\0", $n));
                $left -= $n;
            }
            fclose($fh);
            $out->write(Tar::pad($size));
        }
        $out->write(str_repeat("\0", 1024));
        $out->close();
    }
}

/**
 * Server and helper facts. Every sgp and every helper understand this op:
 * fields may be added, never changed or removed.
 */
final class InfoOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $out->header([
            'ok' => true,
            'helper_version' => Sgp::VERSION,
            'protocol' => Sgp::PROTOCOL,
            'update_protocols' => Sgp::UPDATE_PROTOCOLS,
            'php_version' => PHP_VERSION,
            'os' => PHP_OS,
            'server' => Env::server('SERVER_SOFTWARE'),
            'time' => time(),
            'root' => $c->paths->root,
            'data_dir' => $c->config->dataDir,
            'limits' => [
                'post_max_size' => Env::iniBytes(Env::ini('post_max_size')),
                'upload_max_filesize' => Env::iniBytes(Env::ini('upload_max_filesize')),
                'memory_limit' => Env::iniBytes(Env::ini('memory_limit')),
                'max_execution_time' => (int) Env::ini('max_execution_time'),
                'max_input_time' => (int) Env::ini('max_input_time'),
            ],
            'features' => [
                'exec' => Fs::funcAvailable('exec'),
                'zlib' => function_exists('deflate_init'),
                'set_time_limit' => Fs::funcAvailable('set_time_limit'),
                'lint' => Linter::available(),
                'symlink' => Fs::funcAvailable('symlink') && Fs::funcAvailable('readlink'),
            ],
        ]);
        $out->close();
    }
}

/**
 * Journal entries as JSON lines: the latest one per path for `paths`, or all
 * entries since `since` under `prefix` (at most `limit`, newest last).
 */
final class JournalOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $entries = $c->journal->entries();
        $out->header(['ok' => true]);
        if ($p->has('paths')) {
            $want = array_fill_keys($p->strings('paths'), true);
            $latest = [];
            foreach ($entries as $e) {
                $path = $e['p'] ?? null;
                if (is_string($path) && isset($want[$path])) {
                    $latest[$path] = $e;
                }
            }
            $entries = array_values($latest);
        } else {
            $since = $p->int('since');
            $prefix = $p->str('prefix');
            $sel = [];
            foreach ($entries as $e) {
                $path = $e['p'] ?? null;
                $time = $e['t'] ?? null;
                if (!is_string($path) || !is_int($time)) {
                    continue;
                }
                if ($time >= $since && ($prefix === '' || $path === $prefix || strpos($path, $prefix . '/') === 0)) {
                    $sel[] = $e;
                }
            }
            $entries = array_slice($sel, -max(1, $p->int('limit', 1000)));
        }
        foreach ($entries as $e) {
            $out->write(Json::encode($e) . "\n");
        }
        $out->close();
    }
}

/**
 * Lists, adds or removes keys stored in the data dir. Keys in the helper
 * file can only be changed by replacing the helper.
 */
final class KeyOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $action = $p->str('action', 'list');
        $builtin = $c->config->keys;
        $extra = Keys::added($c->paths->data);
        $id = $p->str('id');
        if ($action !== 'list' && preg_match('/^[A-Za-z0-9_.@-]{1,64}$/', $id) !== 1) {
            throw new HelperError('key', 'invalid key id');
        }
        if ($action !== 'list' && isset($builtin[$id])) {
            throw new HelperError('key', 'key ' . $id . ' is in the helper file; change it with sgp helper rotate-key or helper update');
        }
        if ($action === 'add') {
            $secret = $p->str('secret');
            $bin = base64_decode($secret, true);
            if ($bin === false || strlen($bin) < 16) {
                throw new HelperError('key', 'invalid secret');
            }
            if (isset($extra[$id]) && $id !== $c->user && !$p->bool('replace')) {
                throw new HelperError('key', 'key ' . $id . ' exists');
            }
            $extra[$id] = $secret;
            Keys::write($c->paths, $extra);
        } elseif ($action === 'remove') {
            if (!isset($extra[$id])) {
                throw new HelperError('key', 'no such key');
            }
            unset($extra[$id]);
            Keys::write($c->paths, $extra);
        }
        $out->header(['ok' => true, 'builtin' => array_keys($builtin), 'added' => array_keys($extra), 'user' => $c->user]);
        $out->close();
    }
}

/**
 * Sets or removes advisory locks; locks of others need `force`.
 */
final class LockOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $unlock = $p->bool('unlock');
        $force = $p->bool('force');
        $message = $p->str('message');
        $want = $p->strings('paths');
        $results = FileLock::with($c->paths, 'locks', static function () use ($c, $want, $unlock, $force, $message): array {
            $results = [];
            $locks = Locks::read($c->paths);
            foreach ($want as $rel) {
                $c->paths->check($rel);
                $cur = $locks[$rel] ?? null;
                if ($cur !== null && $cur['u'] !== $c->user && !$force) {
                    $results[] = ['path' => $rel, 'status' => 'locked', 'error' => 'locked by ' . $cur['u']];
                    continue;
                }
                if ($unlock) {
                    unset($locks[$rel]);
                } else {
                    $locks[$rel] = ['u' => $c->user, 't' => time(), 'm' => $message];
                }
                $results[] = ['path' => $rel, 'status' => 'ok'];
            }
            Locks::write($c->paths, $locks);

            return $results;
        });
        $out->header(['ok' => true, 'results' => $results]);
        $out->close();
    }
}

/**
 * Lists the advisory locks.
 */
final class LocksOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $out->header(['ok' => true, 'locks' => (object) Locks::read($c->paths), 'user' => $c->user]);
        $out->close();
    }
}

/**
 * Lists the tree as gzip-able JSON lines: p (path), t (f/d/l/o, e =
 * unreadable), m (mtime), o (mode), and for files s (size) and h (sha1), for
 * symlinks k (target), s and h (link hash). With `githash`, files also get g
 * (git's blob id, computed only when asked). Several prefixes may be given
 * (watch mode lists just the changed paths), excluded directories are not
 * walked, and the work can be split into shards by crc32 of the path.
 */
final class ManifestOp implements Operation
{
    private int $shard = 0;

    private int $shards = 1;

    private Sealer $out;

    private HashCache $cache;

    /** Also report git's blob ids (g), for sgp snapshot. */
    private bool $git = false;

    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $paths = $c->paths;
        $prefixes = $p->has('prefixes') ? $p->strings('prefixes') : [$p->str('prefix')];
        $shard = $p->int('shard');
        $shards = max(1, $p->int('shards', 1));
        $exclude = [];
        foreach ($p->strings('exclude') as $e) {
            $paths->check($e);
            $exclude[$e] = true;
        }
        foreach ($prefixes as $prefix) {
            $paths->check($prefix);
        }
        $this->shard = $shard;
        $this->shards = $shards;
        $inShard = function (string $rel): bool {
            return $this->inShard($rel);
        };
        $under = static function (string $rel) use ($prefixes, $exclude): bool {
            $in = false;
            foreach ($prefixes as $prefix) {
                if ($prefix === '' || $rel === $prefix || strpos($rel, $prefix . '/') === 0) {
                    $in = true;
                    break;
                }
            }
            if (!$in) {
                return false;
            }
            foreach (array_keys($exclude) as $e) {
                if ($rel === $e || strpos($rel, $e . '/') === 0) {
                    return false;
                }
            }

            return true;
        };

        $this->git = $p->bool('githash');
        $cache = new HashCache($paths);
        $this->out = $out;
        $this->cache = $cache;
        $out->header(['ok' => true]);
        if ($p->bool('gzip')) {
            $out->gzip(2);
        }

        foreach ($prefixes as $prefix) {
            $abs = $paths->abs($prefix);
            $st = @lstat($abs);
            if ($st === false || $paths->isReserved($abs) || isset($exclude[$prefix])) {
                continue;
            }
            $t = Fs::statType($st);
            $this->emit($prefix, $abs, $st, $t);
            if ($t !== 'd') {
                continue;
            }
            $stack = [$prefix];
            while ($stack !== []) {
                $dirRel = array_pop($stack);
                $dirAbs = $paths->abs($dirRel);
                foreach (Fs::names($dirAbs) as $n) {
                    $rel = $dirRel === '' ? $n : $dirRel . '/' . $n;
                    $a = $dirAbs . '/' . $n;
                    if (isset($exclude[$rel]) || $paths->isReserved($a) || strpos($n, '.sgp-tmp-') !== false) {
                        continue;
                    }
                    $s = @lstat($a);
                    if ($s === false) {
                        continue;
                    }
                    $t = Fs::statType($s);
                    if ($t === 'd') {
                        $stack[] = $rel;
                    }
                    $this->emit($rel, $a, $s, $t);
                }
            }
        }
        $cache->save(static function (string $rel) use ($under, $inShard): bool {
            return $under($rel) && $inShard($rel);
        });
        $out->close();
    }

    private function inShard(string $rel): bool
    {
        return $this->shards <= 1 || ((int) sprintf('%u', crc32($rel))) % $this->shards === $this->shard;
    }

    /**
     * @param array<int|string, int> $st
     */
    private function emit(string $rel, string $abs, array $st, string $t): void
    {
        if ($rel === '' || !$this->inShard($rel)) {
            return;
        }
        $e = ['p' => $rel, 't' => $t, 'm' => $st['mtime'], 'o' => sprintf('%04o', $st['mode'] & 07777)];
        if ($t === 'f') {
            $h = $this->cache->hash($rel, $abs, $st, $this->git);
            if ($h === null) {
                $e['t'] = 'e';
            } else {
                $e['s'] = $st['size'];
                $e['h'] = $h[0];
                if ($h[1] !== null) {
                    $e['g'] = $h[1];
                }
            }
        } elseif ($t === 'l') {
            $target = @readlink($abs);
            if ($target === false) {
                $e['t'] = 'e';
            } else {
                $e['k'] = $target;
                $e['s'] = strlen($target);
                $e['h'] = Fs::linkHash($target);
            }
        }
        $this->out->write(Json::encode($e) . "\n");
    }
}

/**
 * Creates directories (and their parents).
 */
final class MkdirOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $results = [];
        foreach ($p->strings('paths') as $rel) {
            try {
                $abs = $c->paths->safe($rel);
                $existed = is_dir($abs);
                $c->paths->mkdirs($rel);
                if (!$existed) {
                    $c->journal->append('mkdir', $rel, '-', 'dir');
                }
                $st = stat($abs);
                if ($st === false) {
                    throw new HelperError('io', 'cannot stat directory');
                }
                $results[] = ['path' => $rel, 'status' => $existed ? 'exists' : 'ok',
                    'mode' => sprintf('%04o', $st['mode'] & 07777), 'mtime' => $st['mtime']];
            } catch (HelperError $err) {
                $results[] = Store::failure($rel, $err);
            }
        }
        $out->header(['ok' => true, 'results' => $results]);
        $out->close();
    }
}

}

namespace {

// Entry point of the built helper (appended after all classes by build.php).

// ---- configuration (rendered by `sgp helper render`) ----
//SGP_CONFIG_BEGIN
const SGP_KEYS = ['k1' => 'REPLACE_WITH_BASE64_SECRET'];
const SGP_ROOT = '';                  // '' = directory of this file
const SGP_DATA_DIR = '.sgp-data';     // relative to this file's directory, or absolute
const SGP_ALLOW_HTTP = false;         // allow plain HTTP (testing only)
const SGP_ALLOW_IPS = [];             // empty = any
//SGP_CONFIG_END
// ---- end of configuration ----

error_reporting(E_ALL);
ini_set('display_errors', '0');

\SyncGoPhant\Helper\App::run(\SyncGoPhant\Helper\Config::fromConstants(__FILE__));
}
