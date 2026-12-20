<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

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
