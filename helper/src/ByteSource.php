<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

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
