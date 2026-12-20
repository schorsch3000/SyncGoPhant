<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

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
