<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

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
