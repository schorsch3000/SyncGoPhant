<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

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
