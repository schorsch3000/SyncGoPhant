<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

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
