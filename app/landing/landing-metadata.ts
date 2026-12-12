export const changelogMetadata = {
  title: 'Changelog - Spacewave',
  description: 'See what is new in Spacewave.',
}

export const communityMetadata = {
  title: 'Community - Spacewave',
  description:
    'Join the Spacewave open-source community. Built with Go, TypeScript, React, and WebAssembly. Contribute code, docs, ideas.',
  canonicalPath: '/community',
}

export const dmcaMetadata = {
  title: 'DMCA Policy - Spacewave',
  description:
    'Find Spacewave DMCA policy details, designated agent contact information, takedown notice requirements, and counter-notification steps.',
  canonicalPath: '/dmca',
}

export const landingMetadata = {
  title: 'Spacewave - Self-host anything in the browser',
  description:
    'Free, open-source, local-first platform for file sync, encrypted messaging, device management, and plugins. End-to-end encrypted. Runs in your browser.',
  canonicalPath: '/',
  jsonLd: {
    '@context': 'https://schema.org',
    '@graph': [
      {
        '@type': 'Organization',
        name: 'Aperture Robotics',
        url: 'https://aperture.us',
        logo: 'https://spacewave.app/static/assets/spacewave-icon.png',
        sameAs: [
          'https://spacewave.app',
          'https://github.com/aperturerobotics',
          'https://discord.gg/KJutMESRsT',
        ],
      },
      {
        '@type': 'WebSite',
        name: 'Spacewave',
        url: 'https://spacewave.app',
        description: 'Self-host anything in the browser.',
      },
      {
        '@type': 'WebApplication',
        name: 'Spacewave',
        url: 'https://spacewave.app',
        applicationCategory: 'DeveloperApplication',
        operatingSystem: 'Any',
        browserRequirements: 'Chrome, Firefox, Safari, Edge',
        offers: { '@type': 'Offer', price: '0', priceCurrency: 'USD' },
      },
      {
        '@type': 'FAQPage',
        mainEntity: [
          {
            '@type': 'Question',
            name: 'How is Spacewave different from traditional cloud apps?',
            acceptedAnswer: {
              '@type': 'Answer',
              text: "Spacewave fundamentally rethinks how web apps function. Instead of keeping your data locked on remote servers, Spacewave runs everything directly on your devices while giving you the freedom to store information wherever you want. It's like having all the power of the cloud with the independence of your personal devices.",
            },
          },
          {
            '@type': 'Question',
            name: 'Is my data secure when using Spacewave?',
            acceptedAnswer: {
              '@type': 'Answer',
              text: "Absolutely. Spacewave uses end-to-end encryption and optionally peer-to-peer (P2P) networking. Your data is encrypted on your device and stays private in transport and in storage. Protect your account with a password, a long PIN, or a passkey that can derive keys, and even we can't decrypt it.",
            },
          },
          {
            '@type': 'Question',
            name: 'How does Spacewave handle data portability?',
            acceptedAnswer: {
              '@type': 'Answer',
              text: "Spacewave prioritizes data portability, giving you full control over your information. With just a few clicks, you can move your data between different storage options including your own devices and the cloud. This flexibility ensures you're never tied to a single storage solution and can take your data with you wherever you go.",
            },
          },
          {
            '@type': 'Question',
            name: 'Why is Spacewave open source?',
            acceptedAnswer: {
              '@type': 'Answer',
              text: 'We believe in transparency, community collaboration, and user freedom. Being open source means anyone can inspect our code, contribute improvements, or run their own custom version. This creates trust, accelerates innovation, and ensures Spacewave remains focused on user needs. We invite you to make it your own!',
            },
          },
        ],
      },
    ],
  },
}

export const bifrostMetadata = {
  title: 'Bifrost - Encrypted networking for any device',
  description:
    'Open-source P2P network router. Transport-agnostic, NAT traversal, multiplexed streams, Ed25519 identity. The networking layer behind Spacewave.',
  canonicalPath: '/landing/bifrost',
}

export const chatMetadata = {
  title: 'Spacewave Chat - Talk in a Space you own.',
  description:
    'Try a real Spacewave chat channel in your browser. Messages live in a private Space, encrypted end to end and synced to the devices and people you invite.',
  canonicalPath: '/landing/chat',
}

export const cliMetadata = {
  title: 'Spacewave CLI - Your Spaces from the terminal.',
  description:
    'The spacewave command runs the full Spacewave runtime in your terminal. Create Spaces, write files and link devices from a shell or script.',
  canonicalPath: '/landing/cli',
}

export const controllerbusMetadata = {
  title: 'ControllerBus - The kernel for your distributed system.',
  description:
    'Open-source controller coordination framework. Hot-reload, directive-based, deterministic lifecycle, protobuf config. The coordination layer behind Spacewave.',
  canonicalPath: '/landing/controllerbus',
}

export const devicesMetadata = {
  title: 'Spacewave Devices - Your computers, in one Space.',
  description:
    'Try the Spacewave Computers dashboard in your browser. Link a machine with the Spacewave CLI, or add an SSH host and open a terminal to it.',
  canonicalPath: '/landing/devices',
}

export const driveMetadata = {
  title: 'Spacewave Drive - Your files, on your devices.',
  description:
    'Try a real Spacewave Drive in your browser. Files live in a private Space that syncs to the devices you link, with encrypted cloud backup only if you want it.',
  canonicalPath: '/landing/drive',
}

export const hydraMetadata = {
  title: 'Hydra - A database that lives everywhere you do.',
  description:
    'Open-source P2P data store. Block-DAG, content-addressed, encrypted, multi-backend. The storage layer behind Spacewave apps.',
  canonicalPath: '/landing/hydra',
}

export const notesMetadata = {
  title: 'Spacewave Notes - Write it down. Keep it yours.',
  description:
    'Try a real Spacewave notebook in your browser. Notes are Markdown files in a private Space that syncs to the devices you link.',
  canonicalPath: '/landing/notes',
}

export const pluginsMetadata = {
  title: 'Spacewave Plugins - New kinds of objects, in your Space.',
  description:
    'Try the Spacewave SQL Database plugin in your browser. Plugins in Go or TypeScript add object types and viewers that run on your own devices.',
  canonicalPath: '/landing/plugins',
}

export const licensesMetadata = {
  title: 'Open Source Licenses - Spacewave',
  description:
    'Review the third-party open source software licenses, package notices, SPDX identifiers, and dependency attributions used by Spacewave.',
  canonicalPath: '/licenses',
}

export const pricingMetadata = {
  title: 'Spacewave Pricing',
  description:
    'Spacewave is free forever. Add cloud sync, backup, and collaboration for $8/month. 100 GiB encrypted storage. Cancel anytime.',
  canonicalPath: '/pricing',
  jsonLd: {
    '@context': 'https://schema.org',
    '@type': 'Product',
    name: 'Spacewave Cloud',
    description: 'Cloud sync and backup for Spacewave',
    offers: [
      { '@type': 'Offer', price: '0', priceCurrency: 'USD', name: 'Free' },
      {
        '@type': 'Offer',
        price: '8',
        priceCurrency: 'USD',
        name: 'Cloud',
        priceSpecification: {
          '@type': 'UnitPriceSpecification',
          price: '8',
          priceCurrency: 'USD',
          billingDuration: 'P1M',
        },
      },
    ],
  },
}

export const privacyMetadata = {
  title: 'Privacy Policy - Spacewave',
  description:
    'How Spacewave handles encrypted content, account and billing records, service providers, retention, deletion, and privacy requests.',
  canonicalPath: '/privacy',
}

export const tosMetadata = {
  title: 'Terms of Service - Spacewave',
  description:
    'Spacewave service terms, monthly cloud subscriptions, cancellation, content rights, dispute resolution, and business data processing.',
  canonicalPath: '/tos',
}
