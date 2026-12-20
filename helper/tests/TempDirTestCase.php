<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper\Tests;

use PHPUnit\Framework\TestCase;
use SyncGoPhant\Helper\Config;
use SyncGoPhant\Helper\Context;
use SyncGoPhant\Helper\Fs;
use SyncGoPhant\Helper\Input;
use SyncGoPhant\Helper\Paths;
use SyncGoPhant\Helper\Sealer;

/**
 * A helper installed in a temp dir: <tmp>/sgp.php with the jail <tmp>.
 */
abstract class TempDirTestCase extends TestCase
{
    protected string $dir;

    protected function setUp(): void
    {
        $dir = sys_get_temp_dir() . '/sgp-test-' . bin2hex(random_bytes(6));
        mkdir($dir);
        $this->dir = (string) realpath($dir);
        file_put_contents($this->dir . '/sgp.php', "<?php // helper\n");
    }

    protected function tearDown(): void
    {
        Fs::rmtree($this->dir);
    }

    /**
     * @param array<string, string> $keys
     */
    protected function config(array $keys = ['k1' => 'c2VjcmV0c2VjcmV0c2VjcmV0']): Config
    {
        return new Config($keys, '', '.sgp-data', false, [], $this->dir . '/sgp.php');
    }

    protected function context(?Config $config = null, string $user = 'k1'): Context
    {
        $config ??= $this->config();

        return new Context($config, new Paths($config), $user);
    }

    protected function write(string $rel, string $content): string
    {
        $abs = $this->dir . '/' . $rel;
        if (!is_dir(dirname($abs))) {
            mkdir(dirname($abs), 0777, true);
        }
        file_put_contents($abs, $content);

        return $abs;
    }

    protected static function input(string $payload): Input
    {
        return new Input(new StringSource($payload, 4096), false);
    }

    /**
     * A sealer writing into a memory stream, with its key material.
     *
     * @return array{0: Sealer, 1: resource}
     */
    protected static function sealer(): array
    {
        $mem = fopen('php://memory', 'w+b');
        self::assertIsResource($mem);

        return [new Sealer($mem, str_repeat('s', 32), str_repeat('t', 16), 'PRE', 'sgp resp'), $mem];
    }
}
