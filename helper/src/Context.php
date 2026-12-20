<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Everything an operation needs for one request.
 */
final class Context
{
    public Config $config;

    public Paths $paths;

    /** Key id of the authenticated client. */
    public string $user;

    public Journal $journal;

    public Trash $trash;

    public Store $store;

    public function __construct(Config $config, Paths $paths, string $user)
    {
        $this->config = $config;
        $this->paths = $paths;
        $this->user = $user;
        $this->journal = new Journal($paths, $user);
        $this->trash = new Trash($paths);
        $this->store = new Store($paths, $this->trash, $this->journal);
    }
}
