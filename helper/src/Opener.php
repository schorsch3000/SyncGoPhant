<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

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
