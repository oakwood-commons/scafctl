---
title: "HCL Provider"
weight: 50
aliases:
  - "/docs/tutorials/hcl-provider-tutorial/"
---

# HCL Provider

Parse Terraform/HCL configs into structured AST data, format `.tf`/`.hcl` files cleanly, validate HCL syntax, and generate HCL from structured maps using the `hcl` official plugin provider.

> **Reference:** Full `hcl` input/output schemas and the complete `Supported Block Types` table live in [Provider Reference: `hcl`](../../reference/provider-reference.md#hcl) and [Provider Output Shapes: `hcl`](../../reference/provider-output-shapes.md#hcl).

---

## 1. Parsing Inline Content and `.tf` Files

Use `operation: parse` with either `content` (inline HCL) or `path` (single `.tf`/`.hcl` file or directory):

<!-- tutorial-file: providers/hcl-provider/parse-hcl.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parse-hcl-demo
  version: 1.0.0

spec:
  resolvers:
    config:
      resolve:
        with:
          - provider: hcl
            inputs:
              content: |
                variable "region" {
                  type        = string
                  default     = "us-east-1"
                  description = "Cloud region"
                }
~~~
<!-- /tutorial-file -->

Sample Terraform file `main.tf`:

<!-- tutorial-file: providers/hcl-provider/main.tf -->
~~~hcl
terraform {
  required_version = ">= 1.5.0"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }

  backend "s3" {
    bucket = "my-state-bucket"
    key    = "state.tfstate"
    region = "us-east-1"
  }
}

variable "region" {
  type        = string
  default     = "us-east-1"
  description = "Cloud region"
}

variable "environment" {
  type    = string
  default = "dev"
}

module "vpc" {
  source  = "terraform-aws-modules/vpc/aws"
  version = "5.0.0"
  name    = "main-vpc"
  cidr    = "10.0.0.0/16"
}

resource "aws_instance" "web" {
  ami           = "ami-12345678"
  instance_type = "t3.micro"

  tags = {
    Name = "web-server"
  }
}

output "web_instance_id" {
  value = aws_instance.web.id
}
~~~
<!-- /tutorial-file -->

~~~shell
scafctl run resolver -f parse-hcl.yaml
~~~

When pointing `dir` at a directory of `.tf`/`.tf.json` files (or `paths` at multiple files), parsed `variables`, `resources`, `modules`, `outputs`, `locals`, and `terraform` blocks are merged automatically.

---

## 2. Querying Parsed Blocks with CEL

Combine parsed `hcl` outputs with CEL expressions to audit Terraform configurations (missing descriptions, unpinned module versions, deprecated providers, or required backend settings):

<!-- tutorial-file: providers/hcl-provider/audit-hcl.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: audit-hcl-demo
  version: 1.0.0

spec:
  resolvers:
    config:
      resolve:
        with:
          - provider: hcl
            inputs:
              path: ./main.tf

    audit:
      description: Audit summary of the parsed Terraform configuration
      resolve:
        with:
          - provider: cel
            inputs:
              expression: |
                {
                  "variableNames": _.config.variables.map(v, v.name),
                  "resourceTypes": _.config.resources.map(r, r.type),
                  "moduleCount": size(_.config.modules),
                  "hasBackend": has(_.config.terraform.backend)
                }
~~~
<!-- /tutorial-file -->

~~~shell
scafctl run resolver -f audit-hcl.yaml -o json
~~~

The `hcl` provider supports both `from` (`resolve`) and `transform` capabilities, so solutions can parse HCL in a transform step or extract sub-blocks cleanly without mutating the source file.

---

## 3. Formatting HCL (`format`)

Canonicalize HCL indentation and alignment in memory (`operation: format`):

<!-- tutorial-file: providers/hcl-provider/fmt-hcl.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: fmt-demo
  version: 1.0.0

spec:
  resolvers:
    result:
      resolve:
        with:
          - provider: hcl
            inputs:
              operation: format
              content: |
                variable "region" {
                type=string
                default="us-east-1"
                }
~~~
<!-- /tutorial-file -->

~~~shell
scafctl run resolver -f fmt-hcl.yaml
~~~

Pass a standalone input file (`format-input.yaml`) directly via `--input`:

<!-- tutorial-file: providers/hcl-provider/format-input.yaml -->
~~~yaml
operation: format
content: |
  variable "region" {
  type=string
  default="us-east-1"
  }
~~~
<!-- /tutorial-file -->

~~~shell
scafctl run provider hcl --input '@format-input.yaml' -o json
~~~

---

## 4. Validating HCL (`validate`)

Use `operation: validate` in `resolve` or `transform` resolvers to fail fast on malformed HCL syntax and inspect structured `diagnostics` before downstream actions run.

---

## 5. Generating HCL from Structured Data (`generate`)

Convert structured YAML/CEL maps back into valid `.tf` or `.tfvars` HCL blocks using `operation: generate`:

<!-- tutorial-file: providers/hcl-provider/generate-hcl.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: generate-hcl-demo
  version: 1.0.0

spec:
  resolvers:
    generatedHcl:
      resolve:
        with:
          - provider: hcl
            inputs:
              operation: generate
              blocks:
                variables:
                  - name: region
                    type: string
                    default: us-east-1
                    description: "Cloud region"
                resources:
                  - type: aws_instance
                    name: web
                    attributes:
                      ami: ami-12345
                      instance_type: t3.micro

    generatedJson:
      resolve:
        with:
          - provider: hcl
            inputs:
              operation: generate
              output_format: json
              blocks:
                variables:
                  - name: region
                    type: string
                    default: us-east-1
                resources:
                  - type: aws_instance
                    name: web
                    attributes:
                      ami: ami-12345
                      instance_type: t3.micro
~~~
<!-- /tutorial-file -->

~~~shell
scafctl run resolver -f generate-hcl.yaml
~~~

---

## 6. Running the Provider Directly

Test individual `hcl` operations ad-hoc without creating a solution file:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
# Parse a local Terraform file
scafctl run provider hcl path=./main.tf operation=parse

# Format an HCL snippet inline
scafctl run provider hcl operation=format 'content=resource "null_resource" "demo" {
triggers={a="b"}
}'
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# Parse a local Terraform file
scafctl run provider hcl path=./main.tf operation=parse

# Format an HCL snippet inline
scafctl run provider hcl operation=format content='resource "null_resource" "demo" {
triggers={a="b"}
}'
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

## Next Steps

- [Provider Reference: `hcl`](../../reference/provider-reference.md#hcl) -- Full operations, inputs, and supported HCL block types
- [Provider Output Shapes: `hcl`](../../reference/provider-output-shapes.md#hcl) -- Exact AST output keys
- [File Provider](file-provider-tutorial.md) -- Write generated or formatted HCL cleanly to disk
