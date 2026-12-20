<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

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
