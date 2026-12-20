<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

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
