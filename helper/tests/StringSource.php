<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper\Tests;

use SyncGoPhant\Helper\ByteSource;

/**
 * A ByteSource over a string, returning at most $chunk bytes per read.
 */
final class StringSource implements ByteSource
{
    private string $data;

    private int $pos = 0;

    private int $chunk;

    public function __construct(string $data, int $chunk = 7)
    {
        $this->data = $data;
        $this->chunk = $chunk;
    }

    public function read(int $n): string
    {
        $out = substr($this->data, $this->pos, min($n, $this->chunk));
        $this->pos += strlen($out);

        return $out;
    }
}
