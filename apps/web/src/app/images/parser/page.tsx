"use client";

import { useEffect } from "react";
import { useRouter } from "next/navigation";

export default function ImageParserRedirectPage() {
  const router = useRouter();
  useEffect(() => {
    router.replace("/parser");
  }, [router]);
  return null;
}
